package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	_ "modernc.org/sqlite"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	db, e := sql.Open("sqlite", filepath.Join(t.TempDir(), "usage.db")+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	s, e := Init(db)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func meta(id string) Meta {
	return Meta{Tenant: "tenant", Project: "project", Endpoint: "endpoint", Release: "release", Invocation: id, Attempt: id, MemoryBytes: 256 << 20, Region: "local"}
}
func TestReplayAndUncertainty(t *testing.T) {
	ctx := context.Background()
	source, sink := testStore(t), testStore(t)
	m := meta("one")
	if e := sink.Reserve(ctx, m); e != nil {
		t.Fatal(e)
	}
	if e := source.Start(ctx, m); e != nil {
		t.Fatal(e)
	}
	if e := source.Transition(ctx, m.Invocation, "started"); e != nil {
		t.Fatal(e)
	}
	if e := source.Transition(ctx, m.Invocation, "succeeded"); e != nil {
		t.Fatal(e)
	}
	events, e := source.Pending(ctx)
	if e != nil || len(events) != 3 {
		t.Fatal(events, e)
	}
	for range 3 {
		for _, v := range events {
			if e = sink.Ingest(ctx, v); e != nil {
				t.Fatal(e)
			}
		}
	} // crash after ledger commit, before source ACK
	r, e := sink.Report(ctx, "tenant", "project", 0)
	if e != nil || r.Metered != 1 || r.Admitted != 1 || r.Started != 1 || r.Terminal != 1 {
		t.Fatal(r, e)
	}
	forged := events[2]
	forged.At++
	if sink.Ingest(ctx, forged) != ErrConflict {
		t.Fatal("changed replay accepted")
	}
	forged = events[2]
	forged.Tenant = "other"
	if sink.Ingest(ctx, forged) != ErrConflict {
		t.Fatal("cross tenant accepted")
	}
	unknown := meta("unknown")
	sink.Reserve(ctx, unknown)
	source.Start(ctx, unknown)
	source.Transition(ctx, "unknown", "started")
	if e = source.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	events, _ = source.Pending(ctx)
	for _, v := range events {
		if e = sink.Ingest(ctx, v); e != nil {
			t.Fatal(e)
		}
		source.Ack(ctx, v.ID)
		if v.Invocation == "unknown" && v.Phase == "outcome_unknown" && v.WallMicros != nil {
			t.Fatal("invented unknown wall time")
		}
	}
	r, e = sink.Report(ctx, "tenant", "project", 0)
	if e != nil || r.Unknown != 1 || r.Metered != 1 {
		t.Fatal(r, e)
	}
	// Reservation survived but the source failed before writing its admission.
	if e = sink.Reserve(ctx, meta("orphan")); e != nil {
		t.Fatal(e)
	}
	r, e = sink.Report(ctx, "tenant", "project", 0)
	if e != nil || r.Reserved != 1 {
		t.Fatal(r, e)
	}
}
func TestConcurrentBudgetAndStop(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	s.SetCap(ctx, "tenant", "", "", 2)
	var wg sync.WaitGroup
	var successes atomic.Int32
	for _, id := range []string{"gateway-a1", "gateway-a2", "gateway-b1", "gateway-b2"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if s.Reserve(ctx, meta(id)) == nil {
				successes.Add(1)
			}
		}(id)
	}
	wg.Wait()
	if successes.Load() != 2 {
		t.Fatal(successes.Load())
	}
	s.Stop(ctx, true)
	if s.Reserve(ctx, meta("new")) != ErrLimit {
		t.Fatal("stop bypass")
	}
}
func TestSourceBacklogAndTransactionalRollback(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	m := meta("atomic")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.AdmitTx(ctx, tx, m); e != nil {
		t.Fatal(e)
	}
	tx.Rollback()
	events, e := s.Pending(ctx)
	if e != nil || len(events) != 0 {
		t.Fatal(events, e)
	}
	tx, _ = s.DB.BeginTx(ctx, nil)
	for i := 0; i < 10000; i++ {
		data, _ := json.Marshal(i)
		if _, e = tx.Exec("INSERT INTO usage_outbox(id,data) VALUES(?,?)", string(data), data); e != nil {
			t.Fatal(e)
		}
	}
	tx.Commit()
	if e = s.Start(ctx, m); e != ErrLimit {
		t.Fatal(e)
	}
}
func TestNonbillablePreview(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	m := meta("preview")
	m.Preview = true
	s.Reserve(ctx, m)
	s.Start(ctx, m)
	s.Transition(ctx, m.Invocation, "succeeded")
	if e := s.Flush(ctx); e != nil {
		t.Fatal(e)
	}
	r, e := s.Report(ctx, m.Tenant, m.Project, 0)
	if e != nil || r.Metered != 0 {
		t.Fatal(r, e)
	}
}
func TestStopAppliesToExistingReservation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	m := meta("prior")
	if e := s.Reserve(ctx, m); e != nil {
		t.Fatal(e)
	}
	s.Stop(ctx, true)
	if e := s.Reserve(ctx, m); e != ErrLimit {
		t.Fatal(e)
	}
}
func TestPreviewDoesNotSpendBudget(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	s.SetCap(ctx, "tenant", "", "", 1)
	p := meta("preview-first")
	p.Preview = true
	s.Reserve(ctx, p)
	s.Start(ctx, p)
	s.Transition(ctx, p.Invocation, "succeeded")
	if e := s.Flush(ctx); e != nil {
		t.Fatal(e)
	}
	if e := s.Reserve(ctx, meta("real")); e != nil {
		t.Fatal(e)
	}
}
func TestBudgetViewIncludesDefaultReleaseCap(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if e := s.Reserve(ctx, meta("view")); e != nil {
		t.Fatal(e)
	}
	budgets, e := s.Budgets(ctx, "tenant")
	if e != nil || len(budgets) != 2 {
		t.Fatal(budgets, e)
	}
	if budgets[1].Release != "release" || budgets[1].Cap != 1000 || budgets[1].Used != 1 {
		t.Fatal(budgets)
	}
}
