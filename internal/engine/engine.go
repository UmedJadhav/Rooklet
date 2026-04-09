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
	FunctionV1  Profile = "function-abi-v1"
)

// Config contains host-selected limits. Linear memory excludes compiler/code/Go RSS.
type Config struct {
	Mode               Mode
	MemoryPages        uint32
	MaxArtifactBytes   int
	MaxConcurrent      int
	CompileTimeout     time.Duration
	InvokeTimeout      time.Duration
	CacheArtifactBytes int
	CacheEntries       int
	// TenantCacheBytes enables fixed per-tenant partitions; caller identity must be authorized.
	TenantCacheBytes   map[string]int
	SerializeCacheHits bool // measurement baseline: include compiler gate on warm lookup
}

func DefaultConfig() Config {
	return Config{Mode: Compiler, MemoryPages: 2048, MaxArtifactBytes: 10 << 20, MaxConcurrent: 8, CompileTimeout: 5 * time.Second, InvokeTimeout: time.Second, CacheArtifactBytes: 32 << 20, CacheEntries: 16}
}
func (c Config) validate() error {
	if c.Mode != Compiler && c.Mode != Interpreter {
		return fmt.Errorf("unsupported engine mode")
	}
	if c.Mode == Compiler && !(runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64") {
		return fmt.Errorf("compiler unsupported on this architecture")
	}
	if c.MemoryPages == 0 || c.MemoryPages > 65536 || c.MaxArtifactBytes < 8 || c.MaxArtifactBytes > 10<<20 || c.MaxConcurrent < 1 || c.MaxConcurrent > 128 || c.CompileTimeout <= 0 || c.InvokeTimeout <= 0 || c.CacheArtifactBytes < 8 || c.CacheArtifactBytes > 1<<30 || c.CacheEntries < 1 || c.CacheEntries > 1024 {
		return fmt.Errorf("invalid engine limits")
	}
	total := 0
	if len(c.TenantCacheBytes) > 64 {
		return fmt.Errorf("too many cache tenants")
	}
	for tenant, budget := range c.TenantCacheBytes {
		if tenant == "" || len(tenant) > 128 || budget < 8 || budget > c.CacheArtifactBytes {
			return fmt.Errorf("invalid tenant cache budget")
		}
		total += budget
	}
	if total > c.CacheArtifactBytes {
		return fmt.Errorf("tenant budgets exceed total")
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
	CacheHit         bool          `json:"cache_hit"`
	CompileWait      time.Duration `json:"compile_wait_ns"`
	Compile          time.Duration `json:"compile_ns"`
	Instantiate      time.Duration `json:"instantiate_ns"`
	Execute          time.Duration `json:"execute_ns"`
	GuestMemoryBytes uint64        `json:"guest_memory_bytes"`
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
	config                  Config
	slots                   chan struct{}
	compileGate             chan struct{}
	mu                      sync.Mutex
	closing                 bool
	active                  int
	drained                 chan struct{}
	cache                   map[CacheKey]*cacheEntry
	flights                 map[CacheKey]*compileFlight
	cacheBytes              int
	sequence                uint64
	hits, misses, evictions uint64
	instances               int
	closeOnce               sync.Once
	closeErr                error
}

func New(c Config) (*Engine, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	budgets := make(map[string]int, len(c.TenantCacheBytes))
	for k, v := range c.TenantCacheBytes {
		budgets[k] = v
	}
	c.TenantCacheBytes = budgets
	return &Engine{config: c, slots: make(chan struct{}, c.MaxConcurrent), compileGate: make(chan struct{}, 1), drained: make(chan struct{}), cache: make(map[CacheKey]*cacheEntry), flights: make(map[CacheKey]*compileFlight)}, nil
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
		e.closeOnce.Do(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			for key, entry := range e.cache {
				e.closeErr = errors.Join(e.closeErr, entry.close())
				delete(e.cache, key)
			}
			e.cacheBytes = 0
		})
		return e.closeErr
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

// Program owns a reference to compiled code and one engine admission slot. Calls
// are serial per Program; each call creates and closes fresh mutable guest state.
type Program struct {
	mu       sync.Mutex
	engine   *Engine
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	closed   bool
	profile  Profile
	entry    *cacheEntry
}

func (e *Engine) Compile(ctx context.Context, a Artifact, profile Profile) (*Program, Timings, error) {
	return e.CompileTenant(ctx, "", a, profile)
}

func (e *Engine) CompileTenant(ctx context.Context, tenant string, a Artifact, profile Profile) (program *Program, timing Timings, err error) {
	if len(tenant) > 128 || len(e.config.TenantCacheBytes) > 0 && e.config.TenantCacheBytes[tenant] == 0 {
		return nil, timing, failure(invocation.QuotaRejected, errors.New("tenant cache budget absent"))
	}
	if profile != Pure && profile != WASICommand && profile != FunctionV1 {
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
	key := e.Key(a, profile)
	key.Tenant = tenant
	if !e.config.SerializeCacheHits {
		if cached := e.warmLookup(key); cached != nil {
			ok = true
			timing.CacheHit = true
			return e.program(cached), timing, nil
		}
	}
	leader, shared, sharedErr := e.joinCompile(ctx, key)
	if !leader {
		if sharedErr != nil {
			return nil, timing, sharedErr
		}
		ok = true
		timing.CacheHit = true
		return e.program(shared), timing, nil
	}
	defer func() { e.finishCompile(key, program, err) }()
	waitStart := time.Now()
	select {
	case e.compileGate <- struct{}{}:
		defer func() { <-e.compileGate }()
	case <-ctx.Done():
		return nil, timing, contextFailure(ctx.Err())
	}
	timing.CompileWait = time.Since(waitStart)
	if err := ctx.Err(); err != nil {
		return nil, timing, contextFailure(err)
	}
	if cached := e.lookup(key); cached != nil {
		ok = true
		timing.CacheHit = true
		return e.program(cached), timing, nil
	}
	if err := e.reserve(a.Size(), tenant); err != nil {
		return nil, timing, err
	}
	reserved := true
	defer func() {
		if reserved {
			e.mu.Lock()
			e.cacheBytes -= a.Size()
			e.mu.Unlock()
		}
	}()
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
	if err == nil && (profile == WASICommand || profile == FunctionV1) {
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
	if ctx.Err() != nil {
		_ = compiled.Close(context.Background())
		_ = r.Close(context.Background())
		return nil, timing, contextFailure(ctx.Err())
	}
	entry := &cacheEntry{key: key, artifact: a, runtime: r, compiled: compiled, refs: 1}
	e.mu.Lock()
	e.sequence++
	entry.used = e.sequence
	e.cache[key] = entry
	e.mu.Unlock()
	reserved = false
	ok = true
	return e.program(entry), timing, nil
}
func (p *Program) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	p.engine.mu.Lock()
	p.entry.refs--
	p.engine.mu.Unlock()
	p.entry = nil
	p.runtime = nil
	p.compiled = nil
	p.engine.release()
	return nil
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
	p.engine.instance(1)
	defer p.engine.instance(-1)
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
	values, err := mod.ExportedFunction(export).Call(ctx, append([]uint64(nil), params...)...)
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
