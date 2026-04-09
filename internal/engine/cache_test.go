package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/invocation"
)

func TestCacheCoalescesBoundedCallers(t *testing.T) {
	e := newEngine(t, Interpreter)
	a := artifact(t, "testdata/behavior.wasm")
	// Occupy the gate so every admitted caller is waiting before allowing compile.
	e.compileGate <- struct{}{}
	const n = 8
	var wg sync.WaitGroup
	programs := make(chan *Program, n)
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			p, _, err := e.Compile(context.Background(), a, Pure)
			if err != nil {
				errs <- err
			} else {
				programs <- p
			}
		})
	}
	until := time.Now().Add(time.Second)
	for e.Stats().ActivePrograms != n {
		if time.Now().After(until) {
			t.Fatal("admission not observed")
		}
		time.Sleep(time.Millisecond)
	}
	_, _, err := e.Compile(context.Background(), a, Pure)
	assertCode(t, err, invocation.WorkerUnavailable)
	<-e.compileGate
	wg.Wait()
	close(programs)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	stats := e.Stats()
	if stats.Entries != 1 || stats.Hits != n-1 || stats.Misses != 1 || stats.ArtifactBytes != a.Size() {
		t.Fatalf("%+v", stats)
	}
	for p := range programs {
		r, err := p.Call(context.Background(), "state")
		if err != nil || r.Values[0] != 2 {
			t.Fatal(r, err)
		}
		p.Close()
	}
	if err := e.TrimCache(); err != nil {
		t.Fatal(err)
	}
	stats = e.Stats()
	if stats.Entries != 0 || stats.ArtifactBytes != 0 || stats.ActivePrograms != 0 || stats.ActiveInstances != 0 {
		t.Fatalf("%+v", stats)
	}
}
func TestCompileWaitCancellation(t *testing.T) {
	e := newEngine(t, Interpreter)
	e.compileGate <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, _, err := e.Compile(ctx, artifact(t, "testdata/behavior.wasm"), Pure)
	assertCode(t, err, invocation.Timeout)
	if e.Stats().ActivePrograms != 0 {
		t.Fatal("canceled waiter leaked slot")
	}
	<-e.compileGate
	ctx, cancel2 := context.WithCancel(context.Background())
	cancel2()
	_, _, err = e.Compile(ctx, artifact(t, "testdata/behavior.wasm"), Pure)
	assertCode(t, err, invocation.Cancelled)
	if e.Stats().Entries != 0 {
		t.Fatal("canceled work compiled")
	}
}
func TestCachePinnedBudgetAndEviction(t *testing.T) {
	a := artifact(t, "testdata/behavior.wasm")
	b := artifact(t, "../../labs/wasm-inspect/testdata/add.wasm")
	c := DefaultConfig()
	c.Mode = Interpreter
	c.CacheEntries = 1
	c.CacheArtifactBytes = a.Size()
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(context.Background())
	p, _, err := e.Compile(context.Background(), a, Pure)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.TrimCache(); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.Compile(context.Background(), b, Pure)
	assertCode(t, err, invocation.WorkerUnavailable)
	if s := e.Stats(); s.ArtifactBytes != a.Size() || s.Entries != 1 {
		t.Fatal(s)
	}
	if _, err := p.Call(context.Background(), "state"); err != nil {
		t.Fatal(err)
	}
	p.Close()
	q, _, err := e.Compile(context.Background(), b, Pure)
	if err != nil {
		t.Fatal(err)
	}
	q.Close()
	if s := e.Stats(); s.ArtifactBytes != b.Size() || s.Evictions != 1 {
		t.Fatal(s)
	}
	// Size-budget enforcement is separate from the maximum entry count.
	c.CacheEntries = 8
	c.CacheArtifactBytes = 8
	e2, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e2.Close(context.Background())
	_, _, err = e2.Compile(context.Background(), a, Pure)
	assertCode(t, err, invocation.QuotaRejected)
	if s := e2.Stats(); s.ArtifactBytes != 0 || s.Entries != 0 || s.ActivePrograms != 0 {
		t.Fatal(s)
	}
}
func TestCloseAndEvictionDuringExecution(t *testing.T) {
	e := newEngine(t, Interpreter)
	p, _, err := e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := p.Call(ctx, "loop"); done <- err }()
	until := time.Now().Add(time.Second)
	for e.Stats().ActiveInstances != 1 {
		if time.Now().After(until) {
			t.Fatal("guest not started")
		}
		time.Sleep(time.Millisecond)
	}
	if err := e.TrimCache(); err != nil {
		t.Fatal(err)
	}
	if e.Stats().Entries != 1 {
		t.Fatal("evicted in-use code")
	}
	short, stop := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer stop()
	if err := e.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	_, _, err = e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
	assertCode(t, err, invocation.WorkerUnavailable)
	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	cancel()
	assertCode(t, <-done, invocation.Cancelled)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := e.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := e.Stats(); s.ActivePrograms != 0 || s.ActiveInstances != 0 || s.ArtifactBytes != 0 || s.Entries != 0 {
		t.Fatal(s)
	}
}
func TestCacheKeyCompatibility(t *testing.T) {
	e := newEngine(t, Interpreter)
	a := artifact(t, "testdata/behavior.wasm")
	base := e.Key(a, Pure)
	if base.Engine != Version || base.Go == "" || base.OS == "" || base.Arch == "" || base.Policy == "" {
		t.Fatal(base)
	}
	if base == e.Key(a, WASICommand) {
		t.Fatal("profile collision")
	}
	c := DefaultConfig()
	c.Mode = Compiler
	c.MemoryPages = 3
	other, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	if base == other.Key(a, Pure) {
		t.Fatal("engine config collision")
	}
	if base == e.Key(artifact(t, "testdata/start-trap.wasm"), Pure) {
		t.Fatal("digest collision")
	}
}

func TestFailedCompileReleasesReservation(t *testing.T) {
	e := newEngine(t, Interpreter)
	for range 30 {
		a, _ := NewArtifact([]byte("not-wasm"), 8)
		_, _, err := e.Compile(context.Background(), a, Pure)
		assertCode(t, err, invocation.InvalidArtifact)
	}
	if s := e.Stats(); s.ArtifactBytes != 0 || s.Entries != 0 || s.ActivePrograms != 0 {
		t.Fatal(s)
	}
	p, _, err := e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
}
func TestLRUEvictsOldestIdle(t *testing.T) {
	c := DefaultConfig()
	c.Mode = Interpreter
	c.CacheEntries = 2
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(context.Background())
	a := artifact(t, "testdata/behavior.wasm")
	b := artifact(t, "testdata/start-trap.wasm")
	d := artifact(t, "testdata/start-loop.wasm")
	for _, item := range []Artifact{a, b, a, d} {
		p, _, err := e.Compile(context.Background(), item, Pure)
		if err != nil {
			t.Fatal(err)
		}
		p.Close()
	}
	e.mu.Lock()
	_, hasA := e.cache[e.Key(a, Pure)]
	_, hasB := e.cache[e.Key(b, Pure)]
	e.mu.Unlock()
	if !hasA || hasB {
		t.Fatal("wrong LRU victim")
	}
}

func TestSharedCodeConcurrentFreshInstances(t *testing.T) {
	for _, mode := range []Mode{Interpreter, Compiler} {
		t.Run(string(mode), func(t *testing.T) {
			e := newEngine(t, mode)
			a := artifact(t, "testdata/behavior.wasm")
			var wg sync.WaitGroup
			errs := make(chan error, 8)
			for range 8 {
				p, _, err := e.Compile(context.Background(), a, Pure)
				if err != nil {
					t.Fatal(err)
				}
				wg.Go(func() {
					defer p.Close()
					for range 50 {
						r, err := p.Call(context.Background(), "state")
						if err != nil {
							errs <- err
							return
						}
						if len(r.Values) != 1 || r.Values[0] != 2 {
							errs <- errors.New("shared mutable state")
							return
						}
					}
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}
			if s := e.Stats(); s.Entries != 1 || s.ActivePrograms != 0 || s.ActiveInstances != 0 {
				t.Fatal(s)
			}
		})
	}
}
func TestABIFailureAndCompileBudgetReleaseCache(t *testing.T) {
	c := DefaultConfig()
	c.Mode = Interpreter
	c.CompileTimeout = time.Millisecond
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(context.Background())
	_, _, err = e.Compile(context.Background(), artifact(t, "../../artifacts/engine.wasm"), WASICommand)
	assertCode(t, err, invocation.Timeout)
	if s := e.Stats(); s.ArtifactBytes != 0 || s.ActivePrograms != 0 || s.Entries != 0 {
		t.Fatal(s)
	}
	e.config.CompileTimeout = time.Second
	for range 10 {
		_, _, err = e.Compile(context.Background(), artifact(t, "testdata/wrong-wasi.wasm"), WASICommand)
		assertCode(t, err, invocation.InvalidABI)
	}
	if s := e.Stats(); s.ArtifactBytes != 0 || s.ActivePrograms != 0 || s.Entries != 0 {
		t.Fatal(s)
	}
	p, _, err := e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
}

func TestCachedProgramLeaseEvictionAndIsolation(t *testing.T) {
	c := DefaultConfig()
	c.Mode = Interpreter
	c.CacheEntries = 1
	c.MaxConcurrent = 1
	a := artifact(t, "testdata/behavior.wasm")
	c.CacheArtifactBytes = a.Size()
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(context.Background())
	miss := func(engine *Engine, profile Profile) {
		t.Helper()
		p, hit, err := engine.CachedProgram(context.Background(), a.digest, profile)
		if err != nil || hit || p != nil || engine.Stats().ActivePrograms != 0 {
			t.Fatal("bad miss", hit, err)
		}
	}
	miss(e, Pure)
	p, _, err := e.Compile(context.Background(), a, Pure)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	p, hit, err := e.CachedProgram(context.Background(), a.digest, Pure)
	if err != nil || !hit {
		t.Fatal(hit, err)
	}
	if err = e.TrimCache(); err != nil {
		t.Fatal(err)
	}
	if s := e.Stats(); s.Entries != 1 || s.ArtifactBytes != a.Size() || s.ActivePrograms != 1 {
		t.Fatal("lease/storage", s)
	}
	if _, _, err = e.CachedProgram(context.Background(), a.digest, Pure); err == nil {
		t.Fatal("admission bypass")
	}
	p.Close()
	miss(e, WASICommand)
	other, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	miss(other, Pure)
	if err = e.TrimCache(); err != nil {
		t.Fatal(err)
	}
	miss(e, Pure)
	if s := e.Stats(); s.Entries != 0 || s.ArtifactBytes != 0 {
		t.Fatal(s)
	}
	// Registering another artifact must use the same one-entry/byte budget.
	p, _, err = e.Compile(context.Background(), a, Pure)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	b, err := NewArtifact([]byte{0, 97, 115, 109, 1, 0, 0, 0}, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = e.Compile(context.Background(), b, Pure)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	miss(e, Pure)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err = e.CachedProgram(ctx, b.digest, Pure); err == nil {
		t.Fatal("cancelled lease")
	}
}
