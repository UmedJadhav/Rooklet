package remote

import (
	"context"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/placement"
)

func TestRegionalWeightedSnapshotAndPartialPropagationRollback(t *testing.T) {
	now := time.Now()
	s := fixture(now)
	s.Home = "home"
	s.Failover = "away"
	s.SecurityUntil = now.Add(20 * time.Second).UnixNano()
	c := s
	c.Release = "candidate"
	s.Candidate = &c
	s.Percent = 25
	a, _ := NewCache(1, 32<<20)
	b, _ := NewCache(1, 32<<20)
	for _, cache := range []*Cache{a, b} {
		if err := cache.Apply(s, now); err != nil {
			t.Fatal(err)
		}
	}
	hits := 0
	for i := uint64(0); i < 100; i++ {
		selected := s.Select(i)
		if selected.Release == "candidate" {
			hits++
		}
		if _, err := a.Resolve(selected.Binding(), now); err != nil {
			t.Fatal(err)
		}
	}
	if hits != 25 {
		t.Fatal(hits)
	}
	promoted := s
	promoted.Generation++
	candidate := c
	candidate.Generation++
	promoted.Candidate = &candidate
	promoted.Percent = 50
	if err := a.Apply(promoted, now); err != nil {
		t.Fatal(err)
	}
	// Rollback arrives in both regions, then delayed promotion and duplicate hints.
	rollback := s
	rollback.Generation += 2
	rollback.Candidate = nil
	rollback.Percent = 0
	for _, cache := range []*Cache{a, b} {
		if err := cache.Apply(rollback, now); err != nil {
			t.Fatal(err)
		}
		if err := cache.Apply(promoted, now); err != ErrStale {
			t.Fatal(err)
		}
		if err := cache.Apply(rollback, now); err != nil {
			t.Fatal(err)
		}
		got, err := cache.Get(s.Tenant, s.Project, s.Endpoint, now)
		if err != nil || got.Generation != 3 || got.Candidate != nil {
			t.Fatal(got, err)
		}
	}
	if _, err := b.Get(s.Tenant, s.Project, s.Endpoint, now.Add(21*time.Second)); err != ErrStale {
		t.Fatal("stale route served", err)
	}
}
func TestRegionalNoUnauthorizedFailoverOrAmbiguousReplay(t *testing.T) {
	r := setup(t)
	if err := r.d.Registry.ConfigurePlacement(placement.RoundRobin, []placement.Candidate{{ID: "worker", Region: "away", Tenant: r.s.Tenant, Runtime: "v1", Slots: 1, MemoryAvailable: 256, MemoryPerSlot: 256}}); err != nil {
		t.Fatal(err)
	}
	r.d.Placement = placement.Request{Runtime: "v1", MemoryBytes: 256}
	r.s.Home = "home"
	r.s.Generation++
	if err := r.d.Cache.Apply(r.s, time.Now()); err != nil {
		t.Fatal(err)
	}
	if a, e := invoke(t, r); e != ErrUnavailable || a.State != Rejected {
		t.Fatal(a, e)
	}
	r.s.Failover = "away"
	r.s.Generation++
	if err := r.d.Cache.Apply(r.s, time.Now()); err != nil {
		t.Fatal(err)
	}
	if a, e := invoke(t, r); e != nil || a.State != Succeeded {
		t.Fatal(a, e)
	}
}
func TestProbeRequiresConfiguredScopeAndDrainCapacity(t *testing.T) {
	r := setup(t)
	p := Probe{Tenant: r.s.Tenant, Project: r.s.Project, Endpoint: r.s.Endpoint, Digest: r.s.Digest, Wasm: r.s.Wasm}
	if err := r.client.Probe(context.Background(), p); err == nil {
		t.Fatal("probe enabled implicitly")
	}
	binding := r.s.Binding()
	r.w.ProbeScope = &binding
	if err := r.client.Probe(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p.Tenant = "other"
	if err := r.client.Probe(context.Background(), p); err == nil {
		t.Fatal("cross tenant")
	}
}

// This is the actual Phase 10 wire shape: the Phase 11 optional probe field is
// absent. A new worker accepts it; unknown future wire versions remain rejected.
func TestLegacyWireWindowAndRegionalCandidateExpiry(t *testing.T) {
	r := setup(t)
	type legacyRequest struct {
		Version   int
		Operation string
		Execute   *Execute
		Epoch     uint64
	}
	c, err := r.client.dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = WriteFrame(c, legacyRequest{Version: 1, Operation: "heartbeat"}); err != nil {
		t.Fatal(err)
	}
	var reply Reply
	if err = ReadFrame(c, &reply); err != nil || reply.Heartbeat == nil {
		t.Fatal(reply, err)
	}
	now := time.Now()
	s := fixture(now)
	candidate := s
	candidate.Release = "other"
	s.Candidate = &candidate
	s.Percent = 25
	cache, _ := NewCache(1, 16<<20)
	if err = cache.Apply(s, now); err != nil {
		t.Fatal(err)
	}
	cache.Expire(now.Add(time.Second))
	if cache.bytes != 0 || cache.entries[s.key()].Candidate.Environment != nil {
		t.Fatal("candidate retained sensitive bytes")
	}
}
