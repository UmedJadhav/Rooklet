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
	Digest               [32]byte
	Engine, Go, OS, Arch string
	Mode                 Mode
	Profile              Profile
	MemoryPages          uint32
	Policy               string
}

func (e *Engine) Key(a Artifact, p Profile) CacheKey {
	return CacheKey{a.digest, Version, runtime.Version(), runtime.GOOS, runtime.GOARCH, e.config.Mode, p, e.config.MemoryPages, "core-v2/cancel/debug-off/capabilities-v1"}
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
func (e *Engine) reserve(size int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if size > e.config.CacheArtifactBytes {
		return failure(invocation.QuotaRejected, errors.New("artifact exceeds retained byte budget"))
	}
	for len(e.cache) >= e.config.CacheEntries || e.cacheBytes > e.config.CacheArtifactBytes-size {
		var oldest *cacheEntry
		for _, entry := range e.cache {
			if entry.refs == 0 && (oldest == nil || entry.used < oldest.used) {
				oldest = entry
			}
		}
		if oldest == nil {
			return failure(invocation.WorkerUnavailable, errors.New("cache capacity pinned"))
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
