package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"rooklet.local/rooklet/internal/blob"
	"sync"
	"testing"
	"time"
)

func release(t *testing.T, s *Service, sc Scope, id, artifact string) Release {
	t.Helper()
	r, e := s.Store.CreateRelease(context.Background(), sc, Release{ID: id, Endpoint: "endpoint", Artifact: artifact, Config: "config", ABI: "function-abi-v1"}, id)
	if e != nil {
		t.Fatal(e)
	}
	return r
}

func TestPublicationRaceOutboxReplayAndRetention(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(s.Store.CreateEndpoint(ctx, sc, "endpoint", "ep"))
	must(s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config"))
	ready(t, s, sc, "one")
	ready(t, s, sc, "two")
	release(t, s, sc, "r1", "one")
	release(t, s, sc, "r2", "two")
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"r1", "r2"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, err := s.Store.Publish(ctx, sc, "endpoint", id, 0, "publish-"+id)
			results <- err
		}(id)
	}
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
	first, e := s.Store.Endpoint(ctx, sc, "endpoint")
	must(e)
	other := "r1"
	if first.Active == other {
		other = "r2"
	}
	second, e := s.Store.Publish(ctx, sc, "endpoint", other, 1, "second")
	must(e)
	rollback, e := s.Store.Rollback(ctx, sc, "endpoint", first.Active, 2, "rollback")
	must(e)
	if rollback.Generation != 3 {
		t.Fatal(rollback)
	}
	replay, e := s.Store.Rollback(ctx, sc, "endpoint", first.Active, 2, "rollback")
	must(e)
	if replay != rollback {
		t.Fatal(replay)
	}
	routes, e := OpenRoutes(filepath.Join(t.TempDir(), "routes.db"))
	must(e)
	defer routes.Close()
	for _, event := range []Event{rollback, second, rollback, second} {
		must(routes.Apply(ctx, event))
	}
	got, e := routes.Get(ctx, sc, "endpoint")
	must(e)
	if got.Generation != 3 || got.Release != first.Active {
		t.Fatal(got)
	}
	must(s.Store.Deliver(ctx, routes, 100))
	pending, e := s.Store.Pending(ctx, 100)
	must(e)
	if len(pending) != 0 {
		t.Fatal(pending)
	}
	if e = s.Store.DeleteRelease(ctx, sc, first.Active, "del"); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if e = s.Store.DeleteRelease(ctx, sc, other, "del-other"); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	must(s.Collect(ctx, 100))
	for _, id := range []string{"one", "two"} {
		a, e := s.Store.Artifact(ctx, sc, id)
		must(e)
		if a.State != "ready" || a.GCAfter != 0 {
			t.Fatal(a)
		}
	}
	// A retained but inactive release stays protected while an invocation is pinned.
	release(t, s, sc, "r3", "one")
	_, e = s.Store.Pin(ctx, sc, "r3", "pin", time.Minute)
	must(e)
	if e = s.Store.DeleteRelease(ctx, sc, "r3", "d3"); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	must(s.Store.Unpin(ctx, sc, "pin"))
	must(s.Store.DeleteRelease(ctx, sc, "r3", "d3"))
}
func TestCrossProjectReferences(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	ready(t, s, sc, "artifact")
	other := Scope{sc.Tenant, "other"}
	for _, e := range []error{s.Store.CreateProject(ctx, other, "p"), s.Store.CreateEndpoint(ctx, other, "endpoint", "e"), s.Store.CreateVersion(ctx, other, "config", "config", "{}", "c")} {
		if e != nil {
			t.Fatal(e)
		}
	}
	_, e := s.Store.CreateRelease(ctx, other, Release{ID: "release", Endpoint: "endpoint", Artifact: "artifact", Config: "config", ABI: "function-abi-v1"}, "r")
	if !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
}

func TestGCGraceAndStorageDeletion(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	ready(t, s, sc, "unused")
	// Deliberately age this orphan beyond the initial deployment window.
	if _, e := s.Store.db.Exec("UPDATE artifacts SET expires=1 WHERE id='unused'"); e != nil {
		t.Fatal(e)
	}
	if e := s.Collect(ctx, 100); e != nil {
		t.Fatal(e)
	}
	a, e := s.Store.Artifact(ctx, sc, "unused")
	if e != nil || a.GCAfter <= time.Now().UnixMilli() || a.State != "ready" {
		t.Fatal(a, e)
	}
	if _, e = s.Objects.Get(ctx, objectKey(sc, a)); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Store.db.Exec("UPDATE artifacts SET gc_after=1"); e != nil {
		t.Fatal(e)
	}
	if e = s.Collect(ctx, 100); e != nil {
		t.Fatal(e)
	}
	a, e = s.Store.Artifact(ctx, sc, "unused")
	if e != nil || a.State != "deleted" {
		t.Fatal(a, e)
	}
	if _, e = s.Objects.Get(ctx, objectKey(sc, a)); !errors.Is(e, blob.ErrMissing) {
		t.Fatal(e)
	}
}
func TestReferenceScopeAndRouteExpiry(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(s.Store.CreateEndpoint(ctx, sc, "endpoint", "ep"))
	must(s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config"))
	ready(t, s, sc, "code")
	other := Scope{sc.Tenant, "other"}
	must(s.Store.CreateProject(ctx, other, "project"))
	must(s.Store.CreateVersion(ctx, other, "foreign", "config", "{}", "foreign"))
	must(s.Store.CreateVersion(ctx, other, "secret", "secret", "reference-only", "secret"))
	data := []byte("model")
	_, e := s.Store.Allocate(ctx, other, "model", fmt.Sprintf("%x", sha256.Sum256(data)), "model", int64(len(data)), "model")
	must(e)
	must(s.Upload(ctx, other, "model", bytes.NewReader(data)))
	must(s.Finalize(ctx, other, "model"))
	for _, r := range []Release{{ID: "r1", Config: "foreign"}, {ID: "r2", Config: "config", Secrets: []string{"secret"}}, {ID: "r3", Config: "config", Model: "model"}} {
		r.Endpoint = "endpoint"
		r.Artifact = "code"
		r.ABI = "function-abi-v1"
		if _, e = s.Store.CreateRelease(ctx, sc, r, r.ID); !errors.Is(e, ErrNotFound) {
			t.Fatal(r, e)
		}
	}
	release(t, s, sc, "valid", "code")
	event, e := s.Store.Publish(ctx, sc, "endpoint", "valid", 0, "publish")
	must(e)
	routes, e := OpenRoutes(filepath.Join(t.TempDir(), "routes"))
	must(e)
	defer routes.Close()
	must(routes.Apply(ctx, event))
	must(s.Store.Deliver(ctx, routes, 100))
	_, e = routes.db.Exec("UPDATE routes SET valid_until=1")
	must(e)
	if _, e = routes.Get(ctx, sc, "endpoint"); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	event.ValidUntil = 1
	must(routes.Apply(ctx, event))
	if _, e = routes.Get(ctx, sc, "endpoint"); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	_, e = s.Store.Refresh(ctx, routes, sc, "", 100)
	must(e)
	got, e := routes.Get(ctx, sc, "endpoint")
	must(e)
	if got.Generation != 1 {
		t.Fatal(got)
	}
}
