package remote

import (
	"context"
	"math"
	"path/filepath"
	"rooklet.local/rooklet/internal/actor"
	"rooklet.local/rooklet/internal/placement"
	"sync"
	"testing"
	"time"
)

func TestPlacementReservationAndExpiry(t *testing.T) {
	r, e := NewRegistry(filepath.Join(t.TempDir(), "registry"), []string{"a"}, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	e = r.ConfigurePlacement(placement.CapacityAware, []placement.Candidate{{ID: "a", Tenant: "t", Region: "local", Runtime: "v1", Slots: 1, MemoryAvailable: 100, MemoryPerSlot: 100}})
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	h := Heartbeat{Worker: "a", Epoch: 1, Sequence: 1, PIDs: []actor.PID{{System: 1, ID: 1, Generation: 1}}, Capacity: 1}
	if e = r.Apply(context.Background(), h, now); e != nil {
		t.Fatal(e)
	}
	req := placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: 100}
	l, e := r.AssignFor(now, now.Add(time.Second), req)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.AssignFor(now, now.Add(time.Second), req); e == nil {
		t.Fatal("overcommitted before heartbeat")
	}
	wrong := l
	wrong.PID.Epoch++
	r.Release(wrong)
	if _, e = r.AssignFor(now, now.Add(time.Second), req); e == nil {
		t.Fatal("wrong release")
	}
	r.Release(l)
	l, e = r.AssignFor(now, now.Add(time.Second), req)
	if e != nil {
		t.Fatal(e)
	}
	h.Sequence++
	expired := time.Unix(0, l.Expires)
	if e = r.Apply(context.Background(), h, expired); e != nil {
		t.Fatal(e)
	}
	if _, e = r.AssignFor(expired, expired.Add(time.Second), req); e != nil {
		t.Fatal("expired reservation", e)
	}
}

// Each policy must retain byte ownership, not reconstruct it from slot counts.
func TestPlacementVariableMemoryReservations(t *testing.T) {
	for _, policy := range []placement.Policy{placement.RoundRobin, placement.LeastLoaded, placement.CapacityAware} {
		t.Run(string(policy), func(t *testing.T) {
			r, h, now := memoryRegistry(t, policy, 768, 256)
			request := func(bytes int64) placement.Request {
				return placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: bytes}
			}
			assign := func(at time.Time, bytes int64, until time.Time) Lease {
				t.Helper()
				l, err := r.AssignFor(at, until, request(bytes))
				if err != nil {
					t.Fatal("admission", bytes, err)
				}
				return l
			}
			denied := func(at time.Time, bytes int64) {
				t.Helper()
				if _, err := r.AssignFor(at, at.Add(time.Second), request(bytes)); err != ErrUnavailable {
					t.Fatal("expected capacity rejection", bytes, err)
				}
			}
			large := assign(now, 512, now.Add(time.Second))
			denied(now, 512) // Regression: 512+512 must not fit in 768.
			h.Sequence++
			if err := r.Apply(context.Background(), h, now.Add(time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			denied(now.Add(time.Millisecond), 512)                                         // An idle heartbeat cannot erase a pending/unknown lease.
			small := assign(now.Add(time.Millisecond), 128, now.Add(100*time.Millisecond)) // Debits the 256 slot minimum.
			denied(now.Add(time.Millisecond), 1)
			for _, change := range []func(*Lease){func(l *Lease) { l.ID += "x" }, func(l *Lease) { l.PID.Epoch++ }, func(l *Lease) { l.PID.Actor.Generation++ }, func(l *Lease) { l.Expires++ }} {
				forged := large
				change(&forged)
				r.Release(forged)
				denied(now.Add(time.Millisecond), 1)
			}
			r.Release(large)
			replacement := assign(now.Add(2*time.Millisecond), 512, now.Add(time.Second))
			r.Release(large) // Repeated stale release must not free the replacement.
			denied(now.Add(2*time.Millisecond), 1)
			r.Release(replacement)
			h.Sequence++
			if err := r.Apply(context.Background(), h, now.Add(90*time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			denied(now.Add(90*time.Millisecond), 513) // Unknown small outcome retains its full 256 debit.
			expired := time.Unix(0, small.Expires)
			h.Sequence++
			if err := r.Apply(context.Background(), h, expired); err != nil {
				t.Fatal(err)
			}
			full := assign(expired, 768, expired.Add(time.Second)) // Exact expiry frees only that lease.
			denied(time.Unix(0, small.Expires), 1)
			r.Release(full)
		})
	}
}

func TestPlacementHeartbeatCannotReduceReservedBytes(t *testing.T) {
	for _, policy := range []placement.Policy{placement.RoundRobin, placement.LeastLoaded, placement.CapacityAware} {
		t.Run(string(policy), func(t *testing.T) {
			r, h, now := memoryRegistry(t, policy, 768, 256)
			request := placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: 512}
			lease, err := r.AssignFor(now, now.Add(100*time.Millisecond), request)
			if err != nil {
				t.Fatal(err)
			}
			for _, capacity := range []int{3, 2, 1, 0, 3} {
				h.Sequence++
				h.Capacity = capacity
				if err := r.Apply(context.Background(), h, now); err != nil {
					t.Fatal(err)
				}
				if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
					t.Fatal("heartbeat overcommit", capacity, err)
				}
			}
			// Additional heartbeat-only busy slots retain their configured reservation.
			h.Sequence++
			h.Capacity = 1
			if err := r.Apply(context.Background(), h, now); err != nil {
				t.Fatal(err)
			}
			request.MemoryBytes = 1
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("unaccounted observed busy slot", err)
			}
			h.Epoch++
			h.Sequence = 1
			h.Capacity = 3
			if err := r.Apply(context.Background(), h, now); err != nil {
				t.Fatal(err)
			}
			request.MemoryBytes = 512
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("new epoch forgot unknown reservation", err)
			}
			forged := lease
			forged.PID.Epoch = h.Epoch
			r.Release(forged)
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("new epoch forged release", err)
			}
			request.MemoryBytes = 768
			expired := time.Unix(0, lease.Expires)
			h.Sequence++
			if err := r.Apply(context.Background(), h, expired); err != nil {
				t.Fatal(err)
			}
			if _, err := r.AssignFor(expired, expired.Add(time.Second), request); err != nil {
				t.Fatal("expired debit retained", err)
			}
		})
	}
}

func TestPlacementMemoryArithmeticBounds(t *testing.T) {
	for _, policy := range []placement.Policy{placement.RoundRobin, placement.LeastLoaded, placement.CapacityAware} {
		t.Run(string(policy), func(t *testing.T) {
			r, h, now := memoryRegistry(t, policy, math.MaxInt64, 1)
			request := placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: math.MaxInt64 - 1}
			large, err := r.AssignFor(now, now.Add(time.Second), request)
			if err != nil {
				t.Fatal(err)
			}
			request.MemoryBytes = 2
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("overflow admitted", err)
			}
			request.MemoryBytes = 1
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != nil {
				t.Fatal("last byte", err)
			}
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("budget exhausted", err)
			}
			r.Release(large)
			request.MemoryBytes = math.MaxInt64
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("small debit lost", err)
			}
			h.Sequence++
			h.Capacity = 0
			if err := r.Apply(context.Background(), h, now); err != nil {
				t.Fatal(err)
			}
			request.MemoryBytes = 1
			if _, err := r.AssignFor(now, now.Add(time.Second), request); err != ErrUnavailable {
				t.Fatal("slot ceiling lost", err)
			}
			huge, heartbeat, at := memoryRegistry(t, policy, math.MaxInt64, math.MaxInt64/2+1)
			for _, capacity := range []int{0, 1, 2} {
				heartbeat.Sequence++
				heartbeat.Capacity = capacity
				if err := huge.Apply(context.Background(), heartbeat, at); err != nil {
					t.Fatal(err)
				}
				if _, err := huge.AssignFor(at, at.Add(time.Second), request); err != ErrUnavailable {
					t.Fatal("heartbeat multiplication overflow", capacity, err)
				}
			}
		})
	}
}

func memoryRegistry(t *testing.T, policy placement.Policy, total, perSlot int64) (*Registry, Heartbeat, time.Time) {
	t.Helper()
	r, err := NewRegistry(filepath.Join(t.TempDir(), "registry"), []string{"a"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if err := r.ConfigurePlacement(policy, []placement.Candidate{{ID: "a", Tenant: "t", Region: "local", Runtime: "v1", Slots: 3, MemoryAvailable: total, MemoryPerSlot: perSlot}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	h := Heartbeat{Worker: "a", Epoch: 1, Sequence: 1, PIDs: []actor.PID{{System: 1, ID: 1, Generation: 1}, {System: 1, ID: 2, Generation: 1}, {System: 1, ID: 3, Generation: 1}}, Capacity: 3}
	if err := r.Apply(context.Background(), h, now); err != nil {
		t.Fatal(err)
	}
	return r, h, now
}

func TestConcurrentVariableMemoryAdmission(t *testing.T) {
	for _, policy := range []placement.Policy{placement.RoundRobin, placement.LeastLoaded, placement.CapacityAware} {
		t.Run(string(policy), func(t *testing.T) {
			r, _, now := memoryRegistry(t, policy, 768, 256)
			req := placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: 512}
			type result struct {
				lease Lease
				err   error
			}
			results := make(chan result, 16)
			start := make(chan struct{})
			var calls sync.WaitGroup
			for range 16 {
				calls.Add(1)
				go func() {
					defer calls.Done()
					<-start
					l, err := r.AssignFor(now, now.Add(time.Second), req)
					results <- result{l, err}
				}()
			}
			close(start)
			calls.Wait()
			close(results)
			accepted := 0
			var held Lease
			for result := range results {
				if result.err == nil {
					accepted++
					held = result.lease
				} else if result.err != ErrUnavailable {
					t.Fatal(result.err)
				}
			}
			if accepted != 1 {
				t.Fatal("concurrent byte overcommit", accepted)
			}
			r.Release(held)
			req.MemoryBytes = 256
			for range 3 {
				if _, err := r.AssignFor(now, now.Add(time.Second), req); err != nil {
					t.Fatal("exact-budget fill", err)
				}
			}
			if _, err := r.AssignFor(now, now.Add(time.Second), req); err != ErrUnavailable {
				t.Fatal("fourth slot admitted", err)
			}
		})
	}
}
