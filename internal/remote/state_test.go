package remote

import (
	"context"
	"path/filepath"
	"rooklet.local/rooklet/internal/actor"
	"testing"
	"time"
)

func TestRegistryReorderRestartDrain(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workers.db")
	r, e := NewRegistry(path, []string{"a", "b"}, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	h := Heartbeat{"a", 1, 2, false, []actor.PID{{System: 1, ID: 1, Generation: 1}}, 1}
	if e = r.Apply(ctx, h, now); e != nil {
		t.Fatal(e)
	}
	lease, e := r.Assign(now, now.Add(time.Second))
	if e != nil {
		t.Fatal(e)
	}
	for _, seq := range []uint64{2, 1} {
		h.Sequence = seq
		if r.Apply(ctx, h, now) != ErrStale {
			t.Fatal("reordered heartbeat accepted")
		}
	}
	h.Epoch = 2
	h.Sequence = 1
	if e = r.Apply(ctx, h, now); e != nil {
		t.Fatal(e)
	}
	if r.Current(lease, now) {
		t.Fatal("old epoch current")
	}
	h.Sequence = 2
	h.Draining = true
	if e = r.Apply(ctx, h, now); e != nil {
		t.Fatal(e)
	}
	h.Sequence = 3
	h.Draining = false
	if r.Apply(ctx, h, now) != ErrStale {
		t.Fatal("undrained same epoch")
	}
	r.Close()
	r, e = NewRegistry(path, []string{"a", "b"}, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	h.Epoch = 1
	h.Sequence = 100
	if r.Apply(ctx, h, now) != ErrStale {
		t.Fatal("lost durable epoch")
	}
	if _, e = r.Assign(now, now.Add(time.Second)); e != ErrUnavailable {
		t.Fatal(e)
	}
}
func TestEpochAndJournalRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "epoch")
	n, close, e := HoldEpoch(path)
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
	if _, _, e = HoldEpoch(path); e == nil {
		t.Fatal("concurrent owner")
	}
	close()
	n, close, e = HoldEpoch(path)
	if e != nil || n != 2 {
		t.Fatal(n, e)
	}
	close()
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "journal")
	j, e := OpenJournal(db, 1)
	if e != nil {
		t.Fatal(e)
	}
	if e = j.Admit(ctx, Attempt{InvocationID: "logical", AttemptID: "attempt"}); e != nil {
		t.Fatal(e)
	}
	if j.Transition(ctx, "attempt", Admitted, Succeeded) == nil {
		t.Fatal("illegal state")
	}
	if e = j.Transition(ctx, "attempt", Admitted, Dispatched); e != nil {
		t.Fatal(e)
	}
	j.Close()
	j, e = OpenJournal(db, 1)
	if e != nil {
		t.Fatal(e)
	}
	defer j.Close()
	a, e := j.Get(ctx, "attempt")
	if e != nil || a.State != Unknown {
		t.Fatal(a, e)
	}
	if j.Admit(ctx, Attempt{InvocationID: "other", AttemptID: "other"}) != ErrUnavailable {
		t.Fatal("journal bound")
	}
}
