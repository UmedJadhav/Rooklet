package engine

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestTenantBudgetProtectsHotLease(t *testing.T) {
	a := artifact(t, "testdata/behavior.wasm")
	b := artifact(t, "testdata/start-trap.wasm")
	c := DefaultConfig()
	c.Mode = Interpreter
	c.CacheArtifactBytes = 2 * a.Size()
	c.TenantCacheBytes = map[string]int{"hot": a.Size(), "churn": a.Size()}
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(context.Background())
	// Mutating the caller configuration must not change admission.
	c.TenantCacheBytes["intruder"] = a.Size()
	if _, _, err = e.CompileTenant(context.Background(), "intruder", a, Pure); err == nil {
		t.Fatal("unconfigured tenant")
	}
	p, _, err := e.CompileTenant(context.Background(), "hot", a, Pure)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := p.Call(ctx, "loop"); done <- err }()
	until := time.Now().Add(time.Second)
	for e.Stats().ActiveInstances != 1 {
		if time.Now().After(until) {
			t.Fatal("not executing")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		a2 := a
		if i%2 == 0 {
			a2 = b
		}
		if _, err = e.Prefetch(context.Background(), "churn", a2, Pure); err != nil {
			t.Fatal(err)
		}
	}
	if err = e.TrimCache(); err != nil {
		t.Fatal(err)
	}
	if e.Stats().Entries != 1 {
		t.Fatal("hot lease evicted")
	}
	cancel()
	<-done
	p.Close()
	last, hit, err := e.CompileTenant(context.Background(), "hot", a, Pure)
	if err != nil || !hit.CacheHit {
		t.Fatal(hit, err)
	}
	last.Close()
}
func TestWarmLookupDoesNotWaitForCompiler(t *testing.T) {
	e := newEngine(t, Interpreter)
	a := artifact(t, "testdata/behavior.wasm")
	p, _, err := e.Compile(context.Background(), a, Pure)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	e.compileGate <- struct{}{}
	defer func() { <-e.compileGate }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p, timing, err := e.Compile(ctx, a, Pure)
	if err != nil || !timing.CacheHit || timing.CompileWait != 0 {
		t.Fatal(timing, err)
	}
	p.Close()
}

func TestSingleflightSharesFailureAndReleasesWaiters(t *testing.T) {
	e := newEngine(t, Interpreter)
	e.compileGate <- struct{}{}
	a, err := NewArtifact([]byte("not-wasm"), 8)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _, err := e.Compile(context.Background(), a, Pure); results <- err }()
	}
	deadline := time.Now().Add(time.Second)
	for {
		e.mu.Lock()
		f := e.flights[e.Key(a, Pure)]
		joined := f != nil && f.waiters == 7
		e.mu.Unlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			<-e.compileGate
			wg.Wait()
			t.Fatal("waiters did not join")
		}
		time.Sleep(time.Millisecond)
	}
	<-e.compileGate
	wg.Wait()
	close(results)
	for err := range results {
		if err == nil {
			t.Fatal("invalid compiled")
		}
	}
	if stats := e.Stats(); stats.Misses != 1 || stats.ActivePrograms != 0 || stats.ArtifactBytes != 0 {
		t.Fatal(stats)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.flights) != 0 {
		t.Fatal("flight leak")
	}
}
func TestSingleflightCancelledWaiterDoesNotCancelLeader(t *testing.T) {
	e := newEngine(t, Interpreter)
	e.compileGate <- struct{}{}
	a := artifact(t, "testdata/behavior.wasm")
	leader := make(chan *Program, 1)
	go func() { p, _, _ := e.Compile(context.Background(), a, Pure); leader <- p }()
	deadline := time.Now().Add(time.Second)
	for e.Stats().ActivePrograms != 1 {
		if time.Now().After(deadline) {
			t.Fatal("leader not admitted")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if _, _, err := e.Compile(ctx, a, Pure); err == nil {
		t.Fatal("waiter cancellation")
	}
	<-e.compileGate
	p := <-leader
	if p == nil {
		t.Fatal("leader cancelled")
	}
	p.Close()
	if s := e.Stats(); s.ActivePrograms != 0 || s.Entries != 1 {
		t.Fatal(s)
	}
}
