// Package engine adapts Wazero. It is a local resource boundary, not an OS sandbox.
package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"rooklet.local/rooklet/internal/invocation"
)

const Version = "wazero-v1.12.0"

type Mode string

const (
	Compiler    Mode = "compiler"
	Interpreter Mode = "interpreter"
)

type Profile string

const (
	Pure        Profile = "pure-v1"
	WASICommand Profile = "wasi-command-v1"
)

// Config contains host-selected limits. Linear memory excludes compiler/code/Go RSS.
type Config struct {
	Mode             Mode
	MemoryPages      uint32
	MaxArtifactBytes int
	MaxConcurrent    int
	CompileTimeout   time.Duration
	InvokeTimeout    time.Duration
}

func DefaultConfig() Config { return Config{Compiler, 2048, 10 << 20, 8, 5 * time.Second, time.Second} }
func (c Config) validate() error {
	if c.Mode != Compiler && c.Mode != Interpreter {
		return fmt.Errorf("unsupported engine mode")
	}
	if c.Mode == Compiler && !(runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64") {
		return fmt.Errorf("compiler unsupported on this architecture")
	}
	if c.MemoryPages == 0 || c.MemoryPages > 65536 || c.MaxArtifactBytes < 8 || c.MaxArtifactBytes > 10<<20 || c.MaxConcurrent < 1 || c.MaxConcurrent > 128 || c.CompileTimeout <= 0 || c.InvokeTimeout <= 0 {
		return fmt.Errorf("invalid engine limits")
	}
	return nil
}

// Artifact owns immutable bytes; construction copies the caller's slice.
// Callers own their Artifact lifetime. This value never exposes a mutable view.
type Artifact struct {
	data   string
	digest [32]byte
}

func NewArtifact(data []byte, limit int) (Artifact, error) {
	if limit < 8 || limit > 10<<20 || len(data) > limit || len(data) < 8 {
		return Artifact{}, failure(invocation.InvalidArtifact, errors.New("artifact size"))
	}
	return Artifact{data: string(data), digest: sha256.Sum256(data)}, nil
}
func (a Artifact) Digest() string { return fmt.Sprintf("%x", a.digest) }
func (a Artifact) Size() int      { return len(a.data) }

type Timings struct {
	Compile     time.Duration `json:"compile_ns"`
	Instantiate time.Duration `json:"instantiate_ns"`
	Execute     time.Duration `json:"execute_ns"`
}
type Result struct {
	Stdout  []byte
	Stderr  []byte
	Values  []uint64
	Timings Timings
}

// Engine owns admission. Compile consumes a slot until Program.Close, including
// time waiting for the single compiler. There is no unbounded queue/goroutine.
type Engine struct {
	config      Config
	slots       chan struct{}
	compileGate chan struct{}
	mu          sync.Mutex
	closing     bool
	active      int
	drained     chan struct{}
}

func New(c Config) (*Engine, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &Engine{config: c, slots: make(chan struct{}, c.MaxConcurrent), compileGate: make(chan struct{}, 1), drained: make(chan struct{})}, nil
}
func (e *Engine) admit() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closing {
		return failure(invocation.WorkerUnavailable, errors.New("engine closing"))
	}
	select {
	case e.slots <- struct{}{}:
		e.active++
		return nil
	default:
		return failure(invocation.WorkerUnavailable, errors.New("engine admission full"))
	}
}
func (e *Engine) release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	<-e.slots
	e.active--
	if e.closing && e.active == 0 {
		close(e.drained)
	}
}

// Close stops admission and waits for owners to close their Programs. A context
// timeout leaves admission closed; the caller may retry Close after releasing leases.
func (e *Engine) Close(ctx context.Context) error {
	e.mu.Lock()
	if !e.closing {
		e.closing = true
		if e.active == 0 {
			close(e.drained)
		}
	}
	e.mu.Unlock()
	select {
	case <-e.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (e *Engine) runtimeConfig() wazero.RuntimeConfig {
	var c wazero.RuntimeConfig
	if e.config.Mode == Compiler {
		c = wazero.NewRuntimeConfigCompiler()
	} else {
		c = wazero.NewRuntimeConfigInterpreter()
	}
	return c.WithCoreFeatures(api.CoreFeaturesV2).WithMemoryLimitPages(e.config.MemoryPages).WithCloseOnContextDone(true).WithDebugInfoEnabled(false)
}

// Program owns the compiled code/runtime and one engine admission slot. Calls
// are serial per Program; each call creates and closes fresh mutable guest state.
type Program struct {
	mu       sync.Mutex
	engine   *Engine
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	closed   bool
	profile  Profile
}

func (e *Engine) Compile(ctx context.Context, a Artifact, profile Profile) (*Program, Timings, error) {
	var timing Timings
	if profile != Pure && profile != WASICommand {
		return nil, timing, failure(invocation.InvalidABI, errors.New("unsupported profile"))
	}
	if len(a.data) < 8 || len(a.data) > e.config.MaxArtifactBytes {
		return nil, timing, failure(invocation.InvalidArtifact, errors.New("artifact size"))
	}
	if err := ctx.Err(); err != nil {
		return nil, timing, contextFailure(err)
	}
	if err := e.admit(); err != nil {
		return nil, timing, err
	}
	ok := false
	defer func() {
		if !ok {
			e.release()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, e.config.CompileTimeout)
	defer cancel()
	select {
	case e.compileGate <- struct{}{}:
		defer func() { <-e.compileGate }()
	case <-ctx.Done():
		return nil, timing, contextFailure(ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return nil, timing, contextFailure(err)
	}
	r := wazero.NewRuntimeWithConfig(ctx, e.runtimeConfig())
	start := time.Now()
	compiled, err := r.CompileModule(ctx, []byte(a.data))
	timing.Compile = time.Since(start)
	// Do not launch compile in a detached goroutine. Wazero decoding/validation
	// and single-function compilation are not hard-preemptible by this deadline.
	if ctx.Err() != nil {
		err = contextFailure(ctx.Err())
	} else if err != nil {
		err = failure(invocation.InvalidArtifact, err)
	}
	if err == nil {
		err = validateImportKinds(a.data, profile)
		if err == nil {
			err = validateProfile(compiled, profile)
		}
	}
	if err == nil && profile == WASICommand {
		_, err = wasi_snapshot_preview1.Instantiate(ctx, r)
		if err != nil {
			err = failure(invocation.PlatformError, err)
		} else {
			err = validateWASIImports(compiled, r.Module(wasi_snapshot_preview1.ModuleName))
		}
	}
	if err != nil {
		if compiled != nil {
			_ = compiled.Close(context.Background())
		}
		_ = r.Close(context.Background())
		return nil, timing, err
	}
	ok = true
	return &Program{engine: e, runtime: r, compiled: compiled, profile: profile}, timing, nil
}
func (p *Program) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	err := errors.Join(p.compiled.Close(context.Background()), p.runtime.Close(context.Background()))
	p.engine.release()
	return err
}
func (p *Program) Call(ctx context.Context, export string, params ...uint64) (Result, error) {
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
	if p.profile != Pure {
		return result, failure(invocation.InvalidABI, errors.New("not a pure program"))
	}
	def := p.compiled.ExportedFunctions()[export]
	if def == nil || len(params) != len(def.ParamTypes()) || len(params) > 32 || len(def.ResultTypes()) > 32 || !numericSignature(def) {
		return result, failure(invocation.InvalidABI, errors.New("export signature"))
	}
	start := time.Now()
	mod, err := p.runtime.InstantiateModule(ctx, p.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	result.Timings.Instantiate = time.Since(start)
	if mod != nil {
		defer mod.Close(context.Background())
	}
	if err != nil {
		return result, executionFailure(ctx, err)
	}
	start = time.Now()
	values, err := mod.ExportedFunction(export).Call(ctx, params...)
	result.Timings.Execute = time.Since(start)
	if err != nil {
		return result, executionFailure(ctx, err)
	}
	result.Values = append([]uint64(nil), values...)
	return result, nil
}
func failure(code invocation.Code, err error) error { return &invocation.Error{Code: code, Cause: err} }
func contextFailure(err error) error {
	if errors.Is(err, context.Canceled) {
		return failure(invocation.Cancelled, err)
	}
	return failure(invocation.Timeout, err)
}
func executionFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return contextFailure(ctx.Err())
	}
	return failure(invocation.GuestTrap, err)
}

func numericSignature(def api.FunctionDefinition) bool {
	for _, types := range [][]api.ValueType{def.ParamTypes(), def.ResultTypes()} {
		for _, typ := range types {
			switch typ {
			case api.ValueTypeI32, api.ValueTypeI64, api.ValueTypeF32, api.ValueTypeF64:
			default:
				return false
			}
		}
	}
	return true
}
