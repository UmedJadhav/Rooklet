package prewarm

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"sync"
	"time"
)

//go:embed model.json
var bundled []byte

const retention = 5 * time.Minute
const maxKeys = 256
const maxRecords = 512

type Key struct{ Tenant, Project, Artifact string }
type Observation struct {
	Start, End              time.Time
	ArtifactBytes           int64
	CompileNanos, ColdNanos int64
	MemoryCurrent           int64
	MemoryLimit             int64
	CacheHit                bool
	Success                 bool
}
type Record struct {
	Key           Key       `json:"key"`
	At            time.Time `json:"at"`
	ModelDigest   string    `json:"model_digest"`
	Features      Features  `json:"features"`
	Decision      Decision  `json:"decision"`
	Success       bool      `json:"success"`
	CacheHit      bool      `json:"cache_hit"`
	CompileNanos  int64     `json:"observed_compile_ns"`
	ColdNanos     int64     `json:"observed_path_ns"`
	MemoryCurrent int64     `json:"observed_memory_current"`
}
type history struct {
	last          time.Time
	arrivals      []time.Time
	compile, cold float64
	measured      time.Time
}

// Monitor stores only bounded, short-lived metadata. Caller serializes Observe
// and RemoveTenant with the durable tenant-removal fence; no tombstones here.
type Monitor struct {
	mu        sync.Mutex
	model     Model
	digest    string
	histories map[Key]history
	records   []Record
}

func NewMonitor() *Monitor {
	m, _ := Load(bundled) // A damaged embedded model becomes observable fallback.
	return &Monitor{model: m, digest: fmt.Sprintf("%x", sha256.Sum256(bundled))}
}
func (m *Monitor) prune(now time.Time) {
	for key, h := range m.histories {
		if now.Sub(h.last) > retention {
			delete(m.histories, key)
		}
	}
	kept := m.records[:0]
	for _, r := range m.records {
		if now.Sub(r.At) <= retention {
			kept = append(kept, r)
		}
	}
	clear(m.records[len(kept):])
	m.records = kept
}
func (m *Monitor) Observe(key Key, o Observation) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prune(o.End)
	if m.histories == nil {
		m.histories = make(map[Key]history)
	}
	h, exists := m.histories[key]
	f := Features{AvailableAt: o.End}
	f.Values[2] = float64(o.ArtifactBytes)
	f.Missing = !exists || o.MemoryLimit <= 0 || o.MemoryCurrent <= 0 || !o.Success || !o.Start.After(h.last) || o.End.Before(o.Start)
	if exists {
		f.Values[0] = o.Start.Sub(h.last).Seconds()
	}
	arrivals := make([]time.Time, 0, 128)
	for _, t := range h.arrivals {
		if o.Start.Sub(t) <= 10*time.Second {
			arrivals = append(arrivals, t)
		}
	}
	f.Values[1] = float64(len(arrivals)) / 10
	if len(arrivals) >= 128 {
		f.Missing = true
	} else {
		arrivals = append(arrivals, o.Start)
	}
	// Completed measurements are available for this post-completion decision.
	if o.Success && !o.CacheHit && o.CompileNanos > 0 {
		h.compile = float64(o.CompileNanos) / 1e6
		h.cold = float64(o.ColdNanos) / 1e6
		h.measured = o.End
	}
	f.Values[3] = h.compile
	f.Values[5] = h.cold
	if o.MemoryLimit > 0 {
		f.Values[4] = float64(o.MemoryCurrent) / float64(o.MemoryLimit)
	}
	if h.measured.IsZero() {
		f.Missing = true
	} else if o.End.Sub(h.measured) > 30*time.Second {
		f.AvailableAt = h.measured
	}
	d := Decide(o.End, f, m.model, Constraints{}, time.Millisecond)
	if !exists && len(m.histories) >= maxKeys {
		d.Proposed = false
		d.Allowed = false
		d.Reason = "cardinality"
	} else if o.Start.After(h.last) {
		h.last = o.Start
		h.arrivals = arrivals
		m.histories[key] = h
	}
	r := Record{Key: key, At: o.End, ModelDigest: m.digest, Features: f, Decision: d, Success: o.Success, CacheHit: o.CacheHit, CompileNanos: o.CompileNanos, ColdNanos: o.ColdNanos, MemoryCurrent: o.MemoryCurrent}
	if len(m.records) == maxRecords {
		copy(m.records, m.records[1:])
		m.records = m.records[:maxRecords-1]
	}
	m.records = append(m.records, r)
}
func (m *Monitor) Snapshot(now time.Time, tenant, project string) []Record {
	result := []Record{}
	if m == nil {
		return result
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prune(now)
	for _, r := range m.records {
		if r.Key.Tenant == tenant && r.Key.Project == project {
			result = append(result, r)
		}
	}
	return result
}
func (m *Monitor) RemoveTenant(tenant string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.histories {
		if k.Tenant == tenant {
			delete(m.histories, k)
		}
	}
	kept := m.records[:0]
	for _, r := range m.records {
		if r.Key.Tenant != tenant {
			kept = append(kept, r)
		}
	}
	clear(m.records[len(kept):])
	m.records = kept
}
