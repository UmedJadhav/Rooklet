package prewarm

import (
	"encoding/json"
	"math"
	"os"
	"sync"
	"testing"
	"time"
)

func TestGolden(t *testing.T) {
	m, err := Load(bundled)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("golden_test.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Features    [6]float64
		Probability float64
	}
	if err = json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if got := m.Probability(r.Features); math.Abs(got-r.Probability) > 1e-12 {
			t.Fatal(got, r.Probability)
		}
	}
}
func TestFallbackAndSafety(t *testing.T) {
	m, _ := Load(bundled)
	now := time.Now()
	good := Features{Values: m.Mean, AvailableAt: now}
	c := Constraints{Eligible: true, ArtifactBytes: 1 << 20, FreeSlots: 1, FreeBytes: 128 << 20}
	cases := []struct {
		name   string
		change func(*Features, *Model)
		budget time.Duration
		reason string
	}{
		{"missing", func(f *Features, m *Model) { f.Missing = true }, time.Second, "missing"},
		{"stale", func(f *Features, m *Model) { f.AvailableAt = now.Add(-31 * time.Second) }, time.Second, "stale"},
		{"future", func(f *Features, m *Model) { f.AvailableAt = now.Add(time.Second) }, time.Second, "stale"},
		{"drift", func(f *Features, m *Model) { f.Values[0] = m.Mean[0] + 9*m.Scale[0] }, time.Second, "drift"},
		{"invalid", func(f *Features, m *Model) { f.Values[0] = math.NaN() }, time.Second, "invalid"},
		{"model", func(f *Features, m *Model) { m.Weights[0] = math.NaN() }, time.Second, "model-error"},
		{"budget", func(f *Features, m *Model) {}, 0, "budget"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, model := good, m
			tc.change(&f, &model)
			d := Decide(now, f, model, c, tc.budget)
			if d.Proposed || d.Allowed || d.Applied || d.Reason != tc.reason {
				t.Fatal(d)
			}
		})
	}
	d := Decide(now, good, m, c, time.Second)
	if !d.Proposed || !d.Allowed || d.Applied {
		t.Fatal(d)
	}
	for _, bad := range []Constraints{{}, {true, 11 << 20, 1, 128 << 20}, {true, 1 << 20, 0, 128 << 20}, {true, 1 << 20, 1, 127 << 20}} {
		if d := Decide(now, good, m, bad, time.Second); d.Allowed || d.Applied {
			t.Fatal(d)
		}
	}
}
func TestMonitorBoundsRetentionIsolation(t *testing.T) {
	m := NewMonitor()
	now := time.Now()
	for i := 0; i < 600; i++ {
		m.Observe(Key{Tenant: "a", Project: "p", Artifact: time.Unix(int64(i), 0).String()}, Observation{Start: now, End: now, Success: true})
	}
	if len(m.histories) != maxKeys || len(m.records) != maxRecords {
		t.Fatal(len(m.histories), len(m.records))
	}
	if len(m.Snapshot(now, "b", "p")) != 0 {
		t.Fatal("cross tenant")
	}
	if len(m.Snapshot(now, "a", "other")) != 0 {
		t.Fatal("cross project")
	}
	m.RemoveTenant("a")
	if len(m.histories) != 0 || len(m.records) != 0 {
		t.Fatal("retained deleted state")
	}
	m.Observe(Key{"a", "p", "x"}, Observation{Start: now, End: now})
	if len(m.Snapshot(now.Add(6*time.Minute), "a", "p")) != 0 || len(m.histories) != 0 {
		t.Fatal("retention")
	}
}
func TestConcurrentMonitor(t *testing.T) {
	m := NewMonitor()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			for j := 0; j < 100; j++ {
				now := time.Now()
				m.Observe(Key{"a", "p", "x"}, Observation{Start: now, End: now})
				m.Snapshot(now, "a", "p")
				m.RemoveTenant("a")
			}
		})
	}
	wg.Wait()
}

func TestModelDimensions(t *testing.T) {
	var fields map[string]any
	if err := json.Unmarshal(bundled, &fields); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 5, 7} {
		fields["weights"] = make([]float64, n)
		b, _ := json.Marshal(fields)
		if _, err := Load(b); err == nil {
			t.Fatal("accepted dimensions", n)
		}
	}
}
func TestStaleProfileAndOutOfOrder(t *testing.T) {
	m := NewMonitor()
	now := time.Now()
	key := Key{"a", "p", "x"}
	m.Observe(key, Observation{Start: now, End: now.Add(time.Second), ArtifactBytes: 1500000, CompileNanos: 900000000, ColdNanos: 920000000, MemoryCurrent: 64 << 20, MemoryLimit: 128 << 20, Success: true})
	m.Observe(key, Observation{Start: now.Add(40 * time.Second), End: now.Add(41 * time.Second), ArtifactBytes: 1500000, MemoryCurrent: 64 << 20, MemoryLimit: 128 << 20, Success: true, CacheHit: true})
	got := m.Snapshot(now.Add(41*time.Second), "a", "p")
	if len(got) != 2 || got[1].Decision.Reason != "stale" {
		t.Fatal(got)
	}
	m.Observe(key, Observation{Start: now.Add(20 * time.Second), End: now.Add(42 * time.Second), Success: true})
	got = m.Snapshot(now.Add(42*time.Second), "a", "p")
	if got[2].Decision.Reason != "missing" || !m.histories[key].last.Equal(now.Add(40*time.Second)) {
		t.Fatal(got)
	}
}
func BenchmarkDecision(b *testing.B) {
	m, _ := Load(bundled)
	now := time.Now()
	f := Features{Values: m.Mean, AvailableAt: now}
	b.ReportAllocs()
	for b.Loop() {
		Decide(now, f, m, Constraints{}, time.Millisecond)
	}
}
func BenchmarkShadowObservation(b *testing.B) {
	m := NewMonitor()
	now := time.Now()
	key := Key{"a", "p", "x"}
	b.ReportAllocs()
	for b.Loop() {
		now = now.Add(time.Millisecond)
		m.Observe(key, Observation{Start: now, End: now, ArtifactBytes: 1500000, CompileNanos: 900000000, ColdNanos: 920000000, MemoryCurrent: 64 << 20, MemoryLimit: 128 << 20, Success: true})
	}
}
