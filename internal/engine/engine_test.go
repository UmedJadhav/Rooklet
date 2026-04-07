package engine

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/invocation"
)

func artifact(t *testing.T, path string) Artifact {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewArtifact(b, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
func newEngine(t *testing.T, mode Mode) *Engine {
	t.Helper()
	c := DefaultConfig()
	c.Mode = mode
	// Race instrumentation makes the Go command compiler substantially slower.
	c.CompileTimeout = time.Minute
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := e.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return e
}
func assertCode(t *testing.T, err error, code invocation.Code) {
	t.Helper()
	if err == nil || invocation.ErrorCode(err) != code {
		t.Fatalf("error=%v, want %s", err, code)
	}
}
func TestPureLifecycle(t *testing.T) {
	for _, mode := range []Mode{Interpreter, Compiler} {
		t.Run(string(mode), func(t *testing.T) {
			e := newEngine(t, mode)
			a := artifact(t, "../../labs/wasm-inspect/testdata/add.wasm")
			p, _, err := e.Compile(context.Background(), a, Pure)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			for range 10 {
				r, err := p.Call(context.Background(), "add", 40, 2)
				if err != nil || len(r.Values) != 1 || r.Values[0] != 42 {
					t.Fatalf("%+v %v", r, err)
				}
			}
			_, err = p.Call(context.Background(), "missing")
			assertCode(t, err, invocation.InvalidABI)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err = p.Call(ctx, "add", 1, 2)
			assertCode(t, err, invocation.Cancelled)
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = p.Call(context.Background(), "add", 1, 2)
			assertCode(t, err, invocation.WorkerUnavailable)
		})
	}
}
func TestAdmissionAndClose(t *testing.T) {
	c := DefaultConfig()
	c.MaxConcurrent = 1
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	a := artifact(t, "../../labs/wasm-inspect/testdata/add.wasm")
	p, _, err := e.Compile(context.Background(), a, Pure)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = e.Compile(context.Background(), a, Pure)
	assertCode(t, err, invocation.WorkerUnavailable)
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if err := e.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	_, _, err = e.Compile(context.Background(), a, Pure)
	assertCode(t, err, invocation.WorkerUnavailable)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func TestInvalidArtifactAndImports(t *testing.T) {
	e := newEngine(t, Interpreter)
	for _, path := range []string{"../../labs/wasm-inspect/testdata/log.wasm"} {
		p, _, err := e.Compile(context.Background(), artifact(t, path), Pure)
		if p != nil {
			p.Close()
			t.Fatal("accepted imports")
		}
		assertCode(t, err, invocation.InvalidABI)
	}
	a, _ := NewArtifact([]byte("not wasm"), 100)
	_, _, err := e.Compile(context.Background(), a, Pure)
	assertCode(t, err, invocation.InvalidArtifact)
	if e.active != 0 {
		t.Fatal("failed compile retained admission")
	}
}
func TestArtifactCopiesInput(t *testing.T) {
	b := []byte("12345678")
	a, err := NewArtifact(b, 8)
	if err != nil {
		t.Fatal(err)
	}
	b[0] = '9'
	if a.data != "12345678" {
		t.Fatal("artifact aliases input")
	}
}

func TestCallAdmissionDoesNotQueue(t *testing.T) {
	e := newEngine(t, Interpreter)
	p, _, err := e.Compile(context.Background(), artifact(t, "../../labs/wasm-inspect/testdata/add.wasm"), Pure)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	// Holding the exact execution token makes the admission race deterministic.
	p.mu.Lock()
	done := make(chan error, 1)
	go func() { _, err := p.Call(context.Background(), "add", 1, 2); done <- err }()
	select {
	case err := <-done:
		assertCode(t, err, invocation.WorkerUnavailable)
	case <-time.After(time.Second):
		p.mu.Unlock()
		t.Fatal("busy caller queued")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Call(ctx, "add", 1, 2)
	assertCode(t, err, invocation.Cancelled)
	p.mu.Unlock()
}

func TestPureSignatureBounds(t *testing.T) {
	e := newEngine(t, Interpreter)
	for _, item := range []struct {
		name, export string
		args         []uint64
	}{{"many-results", "many", nil}, {"reference-param", "ref", []uint64{0}}} {
		p, _, err := e.Compile(context.Background(), artifact(t, "testdata/"+item.name+".wasm"), Pure)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Call(context.Background(), item.export, item.args...)
		assertCode(t, err, invocation.InvalidABI)
		p.Close()
	}
}
