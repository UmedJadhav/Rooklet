package control

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/remote"
)

func regionalFixture(t *testing.T) (*Service, Scope) {
	t.Helper()
	s, sc := service(t)
	ctx := context.Background()
	for _, err := range []error{s.Store.CreateEndpoint(ctx, sc, "endpoint", "ep"), s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"one", "two"} {
		ready(t, s, sc, id)
		release(t, s, sc, "r-"+id, id)
	}
	a, _ := service(t)
	b, _ := service(t)
	probe := func(context.Context, remote.Probe) error { return nil }
	s.Regions = map[string]Region{"home": {Objects: a.Objects, Probe: probe}, "away": {Objects: b.Objects, Probe: probe}}
	if err := s.ConfigureResidency(ctx, sc, "endpoint", Residency{"home", "away"}, "residency"); err != nil {
		t.Fatal(err)
	}
	return s, sc
}
func prepareBoth(t *testing.T, s *Service, sc Scope, id string) {
	t.Helper()
	for _, region := range []string{"home", "away"} {
		if err := s.PrepareRegion(context.Background(), sc, id, region); err != nil {
			t.Fatal(err)
		}
	}
}
func TestRegionalAcceptanceReadinessActivationAndRollback(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	status, err := s.Store.RegionalStatus(ctx, sc, "r-one")
	if err != nil || len(status) != 2 || !status[0].Accepted || status[0].State != "accepted" || status[0].RoutingGeneration != 0 {
		t.Fatal(status, err)
	}
	if _, err = s.Store.Publish(ctx, sc, "endpoint", "r-one", 0, "bypass"); err != ErrConflict {
		t.Fatal("legacy bypass", err)
	}
	if err = s.PrepareRegion(ctx, sc, "r-one", "forbidden"); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 0, false, "unready"); err != ErrConflict {
		t.Fatal(err)
	}
	prepareBoth(t, s, sc, "r-one")
	event, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 0, false, "initial")
	if err != nil || event.Generation != 1 {
		t.Fatal(event, err)
	}
	if err = s.ConfigureResidency(ctx, sc, "endpoint", Residency{"away", "home"}, "move"); err != ErrConflict {
		t.Fatal(err)
	}
	if _, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 25, 1, false, "unprepared"); err != ErrConflict {
		t.Fatal(err)
	}
	prepareBoth(t, s, sc, "r-two")
	if _, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 100, 1, false, "jump"); err != ErrConflict {
		t.Fatal("ungated jump", err)
	}
	event, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 25, 1, false, "canary")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Store.DeleteRelease(ctx, sc, "r-two", "delete-canary"); err != ErrConflict {
		t.Fatal(err)
	}
	status, err = s.Store.RegionalStatus(ctx, sc, "r-two")
	if err != nil || status[0].Candidate != "r-two" || status[0].Percent != 25 || status[0].Stable != "r-one" {
		t.Fatal(status, err)
	}
	// A disconnected region can still receive a higher-generation emergency
	// rollback to verified retained bytes; expired readiness cannot promote.
	if _, err = s.Store.db.Exec("UPDATE regional_readiness SET expires=0"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 50, 2, false, "stale-probe"); err != ErrConflict {
		t.Fatal(err)
	}
	event, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 2, true, "rollback")
	if err != nil || event.Generation != 3 {
		t.Fatal(event, err)
	}
	if _, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 50, 2, false, "stale-publisher"); err != ErrConflict {
		t.Fatal(err)
	}
	status, err = s.Store.RegionalStatus(ctx, sc, "r-one")
	if err != nil || status[0].Candidate != "" || status[0].Stable != "r-one" {
		t.Fatal(status, err)
	}
}
func TestRegionalProbeFailureAndAutomaticRollback(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	for _, id := range []string{"r-one", "r-two"} {
		prepareBoth(t, s, sc, id)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 0, false, "initial"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 25, 1, false, "canary"); err != nil {
		t.Fatal(err)
	}
	r := s.Regions["away"]
	r.Probe = func(context.Context, remote.Probe) error { return remote.ErrUnavailable }
	s.Regions["away"] = r
	for i := 0; i < 3; i++ {
		if err := s.CheckRegionalRollouts(ctx); err != nil {
			t.Fatal(err)
		}
		ep, err := s.Store.Endpoint(ctx, sc, "endpoint")
		if err != nil {
			t.Fatal(err)
		}
		want := int64(2)
		if i == 2 {
			want = 3
		}
		if ep.Generation != want {
			t.Fatal(i, ep)
		}
	}
	if err := s.PrepareRegion(ctx, sc, "r-two", "away"); err == nil {
		t.Fatal("dead region ready")
	}
	st, err := s.Store.RegionalStatus(ctx, sc, "r-two")
	if err != nil || st[1].State != "failed" {
		t.Fatal(st, err)
	}
}

type slowReplica struct {
	Objects
	entered chan struct{}
}

func (s slowReplica) Get(ctx context.Context, key string) ([]byte, error) {
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestRegionalSlowReplicaRemovalAndCrossTenant(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	if _, err := s.Store.RegionalStatus(ctx, Scope{"other", sc.Project}, "r-one"); err != ErrNotFound {
		t.Fatal(err)
	}
	r := s.Regions["away"]
	entered := make(chan struct{})
	r.Objects = slowReplica{Objects: r.Objects, entered: entered}
	s.Regions["away"] = r
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.PrepareRegion(call, sc, "r-one", "away") }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("preparation failed before injected read: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("slow read never entered")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r.Objects = r.Objects.(slowReplica).Objects
	s.Regions["away"] = r
	prepareBoth(t, s, sc, "r-one")
	if err := s.RemoveTenant(ctx, sc.Tenant); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"regional_policy", "regional_readiness", "regional_rollout", "regional_failures"} {
		var n int
		if err := s.Store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
	if err := s.PrepareRegion(ctx, sc, "r-one", "home"); err != ErrNotFound {
		t.Fatal("resurrected", err)
	}
}
func TestRegionalFullPromotionCAS(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	for _, id := range []string{"r-one", "r-two"} {
		prepareBoth(t, s, sc, id)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 0, false, "initial"); err != nil {
		t.Fatal(err)
	}
	for i, p := range []int{25, 50, 75, 100} {
		if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", p, int64(i+1), false, fmt.Sprint("step", p)); err != nil {
			t.Fatal(p, err)
		}
	}
	ep, err := s.Store.Endpoint(ctx, sc, "endpoint")
	if err != nil || ep.Active != "r-two" || ep.Previous != "r-one" || ep.Generation != 5 {
		t.Fatal(ep, err)
	}
	if _, err = s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 5, true, "emergency"); err != nil {
		t.Fatal(err)
	}
}

func TestRegionalAdmissionBoundAndDeletionDeadline(t *testing.T) {
	s, sc := regionalFixture(t)
	s.regionalIO <- struct{}{}
	if err := s.PrepareRegion(context.Background(), sc, "r-one", "home"); err != ErrBusy {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.RemoveTenant(ctx, sc.Tenant) }()
	until := time.Now().Add(10 * time.Second)
	for {
		var n int
		if err := s.Store.db.QueryRow("SELECT count(*) FROM tenant_removals WHERE tenant=?", sc.Tenant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("removal intent not committed")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-s.regionalIO
	if err := s.PrepareRegion(context.Background(), sc, "r-one", "home"); err != ErrNotFound {
		t.Fatal("readiness crossed durable removal intent", err)
	}
	if err := s.RemoveTenant(context.Background(), sc.Tenant); err != nil {
		t.Fatal(err)
	}
}

func TestRegionalMonitorCannotAttributeOldPlanToNewGeneration(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	for _, id := range []string{"r-one", "r-two"} {
		prepareBoth(t, s, sc, id)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 0, false, "initial"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 25, 1, false, "canary"); err != nil {
		t.Fatal(err)
	}
	s.afterTransition = func(state string) {
		if state == "regional-observed" {
			if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 50, 2, false, "concurrent"); err != nil {
				t.Fatal(err)
			}
		}
	}
	region := s.Regions["home"]
	region.Probe = func(context.Context, remote.Probe) error { return remote.ErrUnavailable }
	s.Regions["home"] = region
	if err := s.CheckRegionalRollouts(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.Store.db.QueryRow("SELECT count(*) FROM regional_failures WHERE generation=3").Scan(&n); err != nil || n != 0 {
		t.Fatal("old observation attached to new generation", n, err)
	}
	ep, err := s.Store.Endpoint(ctx, sc, "endpoint")
	if err != nil || ep.Generation != 3 {
		t.Fatal(ep, err)
	}
}

func TestRegionalMonitorReplicaTimeoutRecordsFailureWithoutBlockingStore(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	for _, id := range []string{"r-one", "r-two"} {
		prepareBoth(t, s, sc, id)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-one", 100, 0, false, "initial"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", "r-two", 25, 1, false, "canary"); err != nil {
		t.Fatal(err)
	}
	backend := s.Regions["away"]
	backend.Objects = slowReplica{Objects: backend.Objects, entered: make(chan struct{})}
	s.Regions["away"] = backend
	done := make(chan error, 1)
	go func() { done <- s.CheckRegionalRollouts(ctx) }()
	select {
	case <-backend.Objects.(slowReplica).entered:
	case <-time.After(5 * time.Second):
		t.Fatal("replica read not entered")
	}
	call, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := s.Store.CreateEndpoint(call, sc, "independent", "independent"); err != nil {
		t.Fatal("blocked metadata", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replica read unbounded")
	}
	var failures int
	if err := s.Store.db.QueryRow("SELECT consecutive FROM regional_failures WHERE tenant=? AND project=? AND endpoint=?", sc.Tenant, sc.Project, "endpoint").Scan(&failures); err != nil || failures != 1 {
		t.Fatal("timeout lost failure", failures, err)
	}
}
