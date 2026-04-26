package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
)

func modelDeletionRelease(t *testing.T, s *Service, sc Scope) Release {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Store.CreateEndpoint(ctx, sc, "endpoint", "endpoint"))
	must(s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config"))
	ready(t, s, sc, "code")
	raw, err := os.ReadFile("../../models/sensor-v1/bundle.json")
	must(err)
	_, err = s.Store.Allocate(ctx, sc, "model", fmt.Sprintf("%x", sha256.Sum256(raw)), "model", int64(len(raw)), "model")
	must(err)
	must(s.Upload(ctx, sc, "model", bytes.NewReader(raw)))
	must(s.Finalize(ctx, sc, "model"))
	release, err := s.Store.CreateRelease(ctx, sc, Release{ID: "release", Endpoint: "endpoint", Artifact: "code", Model: "model", Config: "config", ABI: "function-abi-v1"}, "release")
	must(err)
	return release
}

func TestModelTelemetryRemovalOrders(t *testing.T) {
	for _, order := range []string{"completion-before-removal", "completion-after-removal", "revoke-fails-after-intent"} {
		t.Run(order, func(t *testing.T) {
			s, sc := service(t)
			ctx := context.Background()
			release := modelDeletionRelease(t, s, sc)
			request := abi.Request{Method: "POST", EscapedPath: "/", Body: []byte(`{"version":"sensor-v1","features":[{"name":"temperature_c","value":40},{"name":"vibration_mm_s","value":5},{"name":"pressure_kpa","value":200}]}`)}
			fixture := &executorFixture{}
			s.Executor = fixture
			// The before order must contain real aggregate state, not an empty clear.
			if _, err := s.execute(ctx, sc, release, request); err != nil {
				t.Fatal(err)
			}
			if got := s.ModelMetrics.Snapshot(time.Now(), sc.Tenant, sc.Project); len(got) != 1 || got[0].Accepted != 1 {
				t.Fatal("missing initial observation", got)
			}
			if got := s.PolicyShadow.Snapshot(time.Now(), sc.Tenant, sc.Project); len(got) != 1 {
				t.Fatal("missing policy observation", got)
			}
			var late chan error
			var barrier *barrierExecutor
			if order == "completion-after-removal" {
				barrier = &barrierExecutor{entered: make(chan struct{}), release: make(chan struct{})}
				s.Executor = barrier
				late = make(chan error, 1)
				go func() { _, err := s.execute(ctx, sc, release, request); late <- err }()
				select {
				case <-barrier.entered:
				case <-time.After(3 * time.Second):
					t.Fatal("executor not entered")
				}
			}
			if order == "revoke-fails-after-intent" {
				fixture.fail = true
			}
			err := s.RemoveTenant(ctx, sc.Tenant)
			if order == "revoke-fails-after-intent" {
				if err != ErrBusy {
					t.Fatal("expected revoke failure", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if barrier != nil {
				close(barrier.release)
				select {
				case err = <-late:
					if err != ErrNotFound {
						t.Fatal("late completion escaped removal fence", err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("late completion stuck")
				}
			}
			// A committed removal intent must also prevent new aggregates even when
			// revocation failed and the code/model bytes are still temporarily available.
			if order == "revoke-fails-after-intent" {
				if _, err = s.execute(ctx, sc, release, request); err != ErrNotFound {
					t.Fatal("post-intent completion escaped fence", err)
				}
			}
			if got := s.PolicyShadow.Snapshot(time.Now(), sc.Tenant, sc.Project); len(got) != 0 {
				t.Fatal("policy telemetry resurrected", got)
			}
			if got := s.ModelMetrics.Snapshot(time.Now(), sc.Tenant, sc.Project); len(got) != 0 {
				t.Fatal("removed tenant telemetry resurrected", got)
			}
		})
	}
}
