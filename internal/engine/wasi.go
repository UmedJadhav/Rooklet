package engine

import (
	"bytes"
	"context"
	"errors"
	"github.com/tetratelabs/wazero/api"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/invocation"
)

const (
	MaxInputBytes  = abi.MaxFrameBytes
	MaxOutputBytes = abi.MaxFrameBytes
	MaxLogBytes    = 64 << 10
)

func validateProfile(c wazero.CompiledModule, profile Profile) error {
	if len(c.ImportedMemories()) != 0 {
		return failure(invocation.InvalidABI, errors.New("imported memory forbidden"))
	}
	for _, f := range c.ImportedFunctions() {
		module, _, _ := f.Import()
		if profile == Pure || module != wasi_snapshot_preview1.ModuleName {
			return failure(invocation.InvalidABI, errors.New("import not allowed"))
		}
	}
	if profile == WASICommand || profile == FunctionV1 {
		f := c.ExportedFunctions()["_start"]
		if f == nil || len(f.ParamTypes()) != 0 || len(f.ResultTypes()) != 0 {
			return failure(invocation.InvalidABI, errors.New("command requires _start () -> ()"))
		}
	}
	return nil
}

// boundedWriter allocates at most limit bytes and remembers an overflow even if
// the guest ignores WASI errno. No arbitrary host writer can block this path.
type boundedWriter struct {
	ctx      context.Context
	data     []byte
	limit    int
	overflow bool
}

func (w *boundedWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(b) > w.limit-len(w.data) {
		w.overflow = true
		return 0, io.ErrShortWrite
	}
	if w.data == nil {
		w.data = make([]byte, 0, w.limit)
	}
	w.data = append(w.data, b...)
	return len(b), nil
}

type requestReader struct {
	ctx context.Context
	r   *bytes.Reader
}

func (r requestReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

// Run invokes a WASI command with a private stdin copy and bounded stdout/stderr.
// Capabilities are fixed: no inherited env, filesystem preopens, network, argv
// or caller-provided host I/O. Clocks are real; default randomness is deterministic
// and not suitable for cryptography. Sleeping is interruptible by this request.
func (p *Program) Run(ctx context.Context, input []byte) (Result, error) {
	if p.profile != WASICommand {
		return Result{}, failure(invocation.InvalidABI, errors.New("not a raw WASI command"))
	}
	return p.run(ctx, input)
}

func (p *Program) run(ctx context.Context, input []byte) (Result, error) {
	return p.runEnvironment(ctx, input, nil)
}

var environmentName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func (p *Program) runEnvironment(ctx context.Context, input []byte, environment map[string]string) (Result, error) {
	var result Result
	ctx, cancel := context.WithTimeout(ctx, p.engine.config.InvokeTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return result, contextFailure(err)
	}
	if !p.mu.TryLock() {
		return result, failure(invocation.WorkerUnavailable, errors.New("program busy"))
	}
	defer p.mu.Unlock()
	if p.closed {
		return result, failure(invocation.WorkerUnavailable, errors.New("program closed"))
	}
	if p.profile != WASICommand && p.profile != FunctionV1 {
		return result, failure(invocation.InvalidABI, errors.New("not a WASI command"))
	}
	if len(input) > MaxInputBytes {
		return result, failure(invocation.QuotaRejected, errors.New("stdin limit"))
	}
	stdin := requestReader{ctx, bytes.NewReader(bytes.Clone(input))}
	stdout := boundedWriter{ctx: ctx, limit: MaxOutputBytes}
	stderr := boundedWriter{ctx: ctx, limit: MaxLogBytes}
	config := wazero.NewModuleConfig().WithName("").WithStartFunctions().WithArgs("rooklet-guest").WithStdin(stdin).WithStdout(&stdout).WithStderr(&stderr).WithSysWalltime().WithSysNanotime().WithNanosleep(func(ns int64) {
		if ns <= 0 {
			return
		}
		timer := time.NewTimer(time.Duration(ns))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	})
	if len(environment) > 32 {
		return result, failure(invocation.QuotaRejected, errors.New("environment count"))
	}
	total := 0
	for key, value := range environment {
		total += len(key) + len(value)
		if !environmentName.MatchString(key) || strings.ContainsRune(value, 0) || total > 4096 {
			return result, failure(invocation.QuotaRejected, errors.New("environment limit"))
		}
		config = config.WithEnv(key, value)
	}
	p.engine.instance(1)
	defer p.engine.instance(-1)
	start := time.Now()
	mod, err := p.runtime.InstantiateModule(ctx, p.compiled, config)
	result.Timings.Instantiate = time.Since(start)
	if mod != nil {
		defer mod.Close(context.Background())
	}
	if err != nil {
		return result, executionFailure(ctx, err)
	}
	if mem := mod.Memory(); mem != nil {
		result.Timings.GuestMemoryBytes = uint64(mem.Size())
	}
	start = time.Now()
	_, err = mod.ExportedFunction("_start").Call(ctx)
	result.Timings.Execute = time.Since(start)
	if mem := mod.Memory(); mem != nil {
		result.Timings.GuestMemoryBytes = max(result.Timings.GuestMemoryBytes, uint64(mem.Size()))
	}
	// proc_exit(0) is successful command termination, including module closure.
	var exit *sys.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 0 {
		err = nil
	}
	if ctx.Err() != nil {
		return result, contextFailure(ctx.Err())
	}
	if stdout.overflow || stderr.overflow {
		return result, failure(invocation.QuotaRejected, errors.New("command output limit"))
	}
	if err != nil {
		return result, executionFailure(ctx, err)
	}
	// The module is closed before these request-owned buffers escape.
	result.Stdout = stdout.data
	result.Stderr = stderr.data
	return result, nil
}

func validateWASIImports(c wazero.CompiledModule, host api.Module) error {
	definitions := host.ExportedFunctionDefinitions()
	for _, f := range c.ImportedFunctions() {
		_, name, _ := f.Import()
		actual := definitions[name]
		if actual == nil || !slices.Equal(f.ParamTypes(), actual.ParamTypes()) || !slices.Equal(f.ResultTypes(), actual.ResultTypes()) {
			return failure(invocation.InvalidABI, errors.New("WASI import signature not supported"))
		}
	}
	return nil
}
