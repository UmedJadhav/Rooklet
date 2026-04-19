package remote

import (
	"context"
	"math"
	"net"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/placement"
)

func TestExecutionBudgetRetainsWireValidationAndClampsEveryFence(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name                                 string
		remaining, absolute, lease, timeWant time.Duration
		fail                                 bool
	}{
		{"local-cap", 20 * time.Second, 20 * time.Second, 25 * time.Second, executor.InvocationLimit, false},
		{"legacy", 4 * time.Second, 4 * time.Second, 4 * time.Second, 4*time.Second - ClockSkew, false},
		{"remaining", time.Second, 20 * time.Second, 20 * time.Second, time.Second - ClockSkew, false},
		{"absolute", 20 * time.Second, time.Second, 20 * time.Second, time.Second - ClockSkew, false},
		{"lease", 20 * time.Second, 20 * time.Second, time.Second, time.Second - ClockSkew, false},
		{"wire-cap", 31 * time.Second, 31 * time.Second, 40 * time.Second, 0, true},
		{"negative-remaining", time.Duration(math.MinInt64), time.Second, time.Second, 0, true},
		{"expired", time.Second, -time.Second, time.Second, 0, true},
		{"expired-lease", time.Second, time.Second, -time.Second, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Execute{Remaining: int64(tc.remaining), Deadline: now.Add(tc.absolute).UnixNano(), Lease: Lease{Expires: now.Add(tc.lease).UnixNano()}}
			got, err := executionBudget(in, now)
			if (err != nil) != tc.fail || got != tc.timeWant {
				t.Fatal(got, err)
			}
		})
	}
}

func TestReservationSurvivesHeartbeatLossAndCleanup(t *testing.T) {
	r, h, now := memoryRegistry(t, placement.RoundRobin, 256, 256)
	req := placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: 256}
	deadline := now.Add(8 * time.Second)
	lease, err := r.AssignFor(now, deadline, req)
	if err != nil || lease.Expires != deadline.Add(ReservationCleanup).UnixNano() {
		t.Fatal(lease, err)
	}
	// Heartbeat expires before work finishes. It must not erase the lease debit.
	later := now.Add(6 * time.Second)
	if _, err := r.AssignFor(later, later.Add(time.Second), req); err != ErrUnavailable {
		t.Fatal("stale member admitted", err)
	}
	h.Sequence++
	if err := r.Apply(context.Background(), h, later); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AssignFor(later, later.Add(time.Second), req); err != ErrUnavailable {
		t.Fatal("new heartbeat forgot unknown work", err)
	}
	cleanup := deadline.Add(time.Second)
	h.Sequence++
	if err := r.Apply(context.Background(), h, cleanup); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AssignFor(cleanup, cleanup.Add(time.Second), req); err != ErrUnavailable {
		t.Fatal("cleanup debit expired early", err)
	}
	expired := time.Unix(0, lease.Expires)
	h.Sequence++
	if err := r.Apply(context.Background(), h, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AssignFor(expired, expired.Add(time.Second), req); err != nil {
		t.Fatal("completed expiry not released", err)
	}
}

type deadlineRunner struct {
	deadline  chan time.Time
	cancelled chan error
}

func (r deadlineRunner) Invoke(ctx context.Context, _ string, _ executor.Request) (executor.Response, executor.Measurement, error) {
	d, _ := ctx.Deadline()
	r.deadline <- d
	<-ctx.Done()
	if r.cancelled != nil {
		r.cancelled <- ctx.Err()
	}
	return executor.Response{}, executor.Measurement{}, ctx.Err()
}

func TestWorkerActualContextStopsAtLeaseOrCredentialCutoff(t *testing.T) {
	for _, boundary := range []string{"lease", "credential"} {
		t.Run(boundary, func(t *testing.T) {
			r := setup(t)
			capture := deadlineRunner{deadline: make(chan time.Time, 1)}
			r.w.runner = capture
			now := time.Now()
			lease, err := r.d.Registry.Assign(now, now.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			cutoff := now.Add(500 * time.Millisecond)
			if boundary == "lease" {
				lease.Expires = cutoff.UnixNano() // Legacy short lease, no cleanup subtraction.
			} else {
				snapshot := r.s
				snapshot.SecurityUntil = cutoff.UnixNano()
				cache, err := NewCache(1, 16<<20)
				if err != nil {
					t.Fatal(err)
				}
				if err := cache.Apply(snapshot, now); err != nil {
					t.Fatal(err)
				}
				r.w.Cache = cache
			}
			in := Execute{InvocationID: "cutoff", AttemptID: "cutoff-attempt", Lease: lease, Binding: r.s.Binding(), Deadline: now.Add(time.Second).UnixNano(), Remaining: int64(time.Second), Request: abi.Request{Method: "GET", EscapedPath: "/"}}
			err = r.client.Exchange(context.Background(), Request{Version: Version, Operation: "execute", Execute: &in}, func(conn net.Conn) error {
				var reply Reply
				if err := ReadFrame(conn, &reply); err != nil {
					return err
				}
				if reply.State != Started {
					t.Fatal(reply)
				}
				if err := ReadFrame(conn, &reply); err != nil {
					return err
				}
				if reply.State != Unknown {
					t.Fatal(reply)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			got := <-capture.deadline
			want := cutoff.Add(-ClockSkew)
			if got.UnixNano() > want.UnixNano() || got.UnixNano() < want.Add(-20*time.Millisecond).UnixNano() {
				t.Fatal("boundary not actual context cutoff", got, want)
			}
			if time.Now().After(now.Add(time.Second)) {
				t.Fatal("worker waited for longer caller deadline")
			}
		})
	}
}

func TestWorkerServerShutdownCancelsActiveExecution(t *testing.T) {
	r := setup(t)
	capture := deadlineRunner{deadline: make(chan time.Time, 1), cancelled: make(chan error, 1)}
	r.w.runner = capture
	done := make(chan struct{})
	go func() { invoke(t, r); close(done) }()
	select {
	case <-capture.deadline:
	case <-time.After(time.Second):
		t.Fatal("runner not admitted")
	}
	r.cancel()
	select {
	case err := <-capture.cancelled:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server root did not cancel execution")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("exchange not joined")
	}
}
