package remote

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"
)

func fixture(now time.Time) Snapshot {
	b := []byte("immutable fixture")
	return Snapshot{Tenant: "t", Project: "p", Endpoint: "e", Release: "r", Digest: fmt.Sprintf("%x", sha256.Sum256(b)), CredentialHash: CredentialHash("credential"), Generation: 1, RouteUntil: now.Add(time.Minute).UnixNano(), SecurityUntil: now.Add(time.Second).UnixNano(), Wasm: b, Environment: map[string]string{"SECRET_KEY": "value"}}
}
func TestCacheOutageExpiryReorderBounds(t *testing.T) {
	now := time.Now()
	c, _ := NewCache(1, 16<<20)
	s := fixture(now)
	if e := c.Apply(s, now); e != nil {
		t.Fatal(e)
	}
	s.Wasm[0] = 'X'
	got, e := c.Get("t", "p", "e", now)
	if e != nil || got.Wasm[0] == 'X' {
		t.Fatal("not owned")
	}
	s = got
	s.Generation = 2
	if e = c.Apply(s, now); e != nil {
		t.Fatal(e)
	}
	s.Generation = 1
	if c.Apply(s, now) != ErrStale {
		t.Fatal("reorder")
	}
	s.Endpoint = "other"
	if c.Apply(s, now) != ErrUnavailable {
		t.Fatal("bound")
	}
	if _, e = c.Get("t", "p", "e", now.Add(500*time.Millisecond)); e != nil {
		t.Fatal("bounded outage", e)
	}
	if _, e = c.Get("t", "p", "e", now.Add(time.Second)); e != ErrStale {
		t.Fatal("security expiry")
	}
	c.Expire(now.Add(time.Second))
	if c.bytes != 0 || len(c.entries["t/p/e"].Environment) != 0 {
		t.Fatal("expired bytes retained")
	}
}

type missingSource struct{ calls int }

func (s *missingSource) Fetch(context.Context) (Snapshot, error) {
	s.calls++
	return Snapshot{}, ErrUnavailable
}
func TestControlRetryBound(t *testing.T) {
	s := &missingSource{}
	c, _ := NewCache(1, 16<<20)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if Refresh(ctx, s, c) == nil || s.calls != 3 {
		t.Fatal(s.calls)
	}
}

type fixedSource struct {
	s     Snapshot
	calls chan struct{}
}

func (s fixedSource) Fetch(context.Context) (Snapshot, error) {
	select {
	case s.calls <- struct{}{}:
	default:
	}
	return s.s, nil
}
func TestEventAndPeriodicRecovery(t *testing.T) {
	c, _ := NewCache(1, 16<<20)
	source := fixedSource{fixture(time.Now()), make(chan struct{}, 10)}
	events := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); Reconcile(ctx, source, c, events, 200*time.Millisecond) }()
	defer func() { cancel(); <-done }()
	events <- struct{}{}
	select {
	case <-source.calls:
	case <-time.After(time.Second):
		t.Fatal("event did not refresh")
	}
	select {
	case <-source.calls:
	case <-time.After(time.Second):
		t.Fatal("lost event blocked reconciliation")
	}
}
