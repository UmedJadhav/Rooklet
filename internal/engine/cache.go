package engine

import (
	"context"
	"errors"
	"runtime"

	"github.com/tetratelabs/wazero"
	"rooklet.local/rooklet/internal/invocation"
)

// CacheKey is local-process compatibility identity, never tenant authorization.
// No disk/remote cache is loaded. Changes to capabilities or engine flags require
// a policy revision; retained code never crosses engine instances or processes.
type CacheKey struct {
	Tenant               string
	Digest               [32]byte
	Engine, Go, OS, Arch string
	Mode                 Mode
	Profile              Profile
	MemoryPages          uint32
	Policy               string
}

func (e *Engine) Key(a Artifact, p Profile) CacheKey {
	return CacheKey{"", a.digest, Version, runtime.Version(), runtime.GOOS, runtime.GOARCH, e.config.Mode, p, e.config.MemoryPages, "core-v2/cancel/debug-off/capabilities-v1"}
}

type cacheEntry struct {
	key      CacheKey
	artifact Artifact
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	refs     int
	used     uint64
}

func (c *cacheEntry) close() error {
	return errors.Join(c.compiled.Close(context.Background()), c.runtime.Close(context.Background()))
}
func (e *Engine) program(c *cacheEntry) *Program {
	return &Program{engine: e, runtime: c.runtime, compiled: c.compiled, profile: c.key.Profile, entry: c}
}

// lookup and reserve run with compileGate held. Concurrent same-digest misses
// recheck after that gate, so exactly one successful compile populates the entry.
func (e *Engine) lookup(key CacheKey) *cacheEntry {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.cache[key]; c != nil {
		e.hits++
		e.sequence++
		c.used = e.sequence
		c.refs++
		return c
	}
	e.misses++
	return nil
}

// warmLookup never queues behind compilation. The mutex pins the entry before
// eviction can close it; admission already bounds the number of callers.
func (e *Engine) warmLookup(key CacheKey) *cacheEntry {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.cache[key]
	if c != nil {
		e.hits++
		e.sequence++
		c.used = e.sequence
		c.refs++
	}
	return c
}
func (e *Engine) reserve(size int, tenant string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	budget := e.config.CacheArtifactBytes
	if len(e.config.TenantCacheBytes) > 0 {
		budget = e.config.TenantCacheBytes[tenant]
	}
	if size > budget {
		return failure(invocation.QuotaRejected, errors.New("artifact exceeds retained byte budget"))
	}
	tenantBytes := 0
	for _, entry := range e.cache {
		if entry.key.Tenant == tenant {
			tenantBytes += entry.artifact.Size()
		}
	}
	for len(e.cache) >= e.config.CacheEntries || e.cacheBytes > e.config.CacheArtifactBytes-size || tenantBytes > budget-size {
		var oldest *cacheEntry
		for _, entry := range e.cache {
			if entry.refs == 0 && (len(e.config.TenantCacheBytes) == 0 || entry.key.Tenant == tenant) && (oldest == nil || entry.used < oldest.used) {
				oldest = entry
			}
		}
		if oldest == nil {
			return failure(invocation.WorkerUnavailable, errors.New("cache capacity pinned"))
		}
		if oldest.key.Tenant == tenant {
			tenantBytes -= oldest.artifact.Size()
		}
		if err := e.evict(oldest); err != nil {
			return failure(invocation.PlatformError, err)
		}
	}
	// Includes pending compiler input, not just idle entries. No overcommit when
	// all cache entries are pinned by active programs.
	e.cacheBytes += size
	return nil
}
func (e *Engine) evict(entry *cacheEntry) error {
	err := entry.close()
	delete(e.cache, entry.key)
	e.cacheBytes -= entry.artifact.Size()
	e.evictions++
	return err
}

// TrimCache evicts idle entries only. Busy compilation rejects immediately.
// Retained in-use entries remain charged until their owners release them.
func (e *Engine) TrimCache() error {
	select {
	case e.compileGate <- struct{}{}:
		defer func() { <-e.compileGate }()
	default:
		return failure(invocation.WorkerUnavailable, errors.New("compiler busy"))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var err error
	for _, entry := range e.cache {
		if entry.refs == 0 {
			err = errors.Join(err, e.evict(entry))
		}
	}
	return err
}

// Stats reports exact artifact storage bytes and entry counts, NOT native code
// bytes or process RSS: Wazero exposes neither a compiled size nor quota API.
type Stats struct {
	ActivePrograms  int    `json:"active_programs"`
	ActiveInstances int    `json:"active_instances"`
	ArtifactBytes   int    `json:"artifact_cache_bytes"`
	Entries         int    `json:"compiled_entries"`
	Hits            uint64 `json:"cache_hits"`
	Misses          uint64 `json:"cache_misses"`
	Evictions       uint64 `json:"cache_evictions"`
}

func (e *Engine) Stats() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return Stats{e.active, e.instances, e.cacheBytes, len(e.cache), e.hits, e.misses, e.evictions}
}
func (e *Engine) instance(delta int) { e.mu.Lock(); e.instances += delta; e.mu.Unlock() }

// CachedProgram acquires the same bounded cache lease as Compile, without
// retaining or copying source bytes. A miss is pre-execution and consumes no
// admission slot after return. The caller must close a returned Program.
func (e *Engine) CachedProgram(ctx context.Context, digest [32]byte, profile Profile) (*Program, bool, error) {
	if profile != Pure && profile != WASICommand && profile != FunctionV1 {
		return nil, false, failure(invocation.InvalidABI, errors.New("unsupported profile"))
	}
	if err := ctx.Err(); err != nil {
		return nil, false, contextFailure(err)
	}
	if err := e.admit(); err != nil {
		return nil, false, err
	}
	leased := false
	defer func() {
		if !leased {
			e.release()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, e.config.CompileTimeout)
	defer cancel()
	select {
	case e.compileGate <- struct{}{}:
		defer func() { <-e.compileGate }()
	case <-ctx.Done():
		return nil, false, contextFailure(ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return nil, false, contextFailure(err)
	}
	entry := e.lookup(e.Key(Artifact{digest: digest}, profile))
	if entry == nil {
		return nil, false, nil
	}
	leased = true
	return e.program(entry), true, nil
}

// Prefetch compiles a deployment artifact without instantiating or executing it.
// It uses exactly the normal admission, byte partition and lease ownership. It
// creates no background work; cancellation/failure returns to the deployer.
func (e *Engine) Prefetch(ctx context.Context, tenant string, a Artifact, p Profile) (Timings, error) {
	program, timing, err := e.CompileTenant(ctx, tenant, a, p)
	if program != nil {
		err = errors.Join(err, program.Close())
	}
	return timing, err
}

// At most MaxConcurrent flights/waiters exist because admission precedes this
// table. Successful results hold one extra reference until every joined waiter
// has acquired its own lease or cancelled. Errors are shared too.
type compileFlight struct {
	done     chan struct{}
	waiters  int
	entry    *cacheEntry
	err      error
	finished bool
}

func (e *Engine) joinCompile(ctx context.Context, key CacheKey) (bool, *cacheEntry, error) {
	e.mu.Lock()
	f := e.flights[key]
	if f == nil {
		e.flights[key] = &compileFlight{done: make(chan struct{})}
		e.mu.Unlock()
		return true, nil, nil
	}
	f.waiters++
	e.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var entry *cacheEntry
	err := ctx.Err()
	if err != nil {
		err = contextFailure(err)
	} else {
		err = f.err
		entry = f.entry
		if entry != nil {
			entry.refs++
			e.hits++
		}
	}
	f.waiters--
	if f.finished && f.waiters == 0 {
		if f.entry != nil {
			f.entry.refs--
		}
		delete(e.flights, key)
	}
	return false, entry, err
}
func (e *Engine) finishCompile(key CacheKey, p *Program, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f := e.flights[key]
	f.err = err
	f.finished = true
	if p != nil {
		f.entry = p.entry
	}
	if f.waiters == 0 {
		delete(e.flights, key)
	} else if f.entry != nil {
		f.entry.refs++
	}
	close(f.done)
}
