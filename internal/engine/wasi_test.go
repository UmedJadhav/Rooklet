package engine

import (
	"context"
	"encoding/json"
	"rooklet.local/rooklet/internal/invocation"
	"testing"
	"time"
)

func TestFailureAndState(t *testing.T) {
	for _, mode := range []Mode{Interpreter, Compiler} {
		t.Run(string(mode), func(t *testing.T) {
			c := DefaultConfig()
			c.Mode = mode
			c.MemoryPages = 2
			c.InvokeTimeout = 20 * time.Millisecond
			e, err := New(c)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close(context.Background())
			p, _, err := e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			for range 100 {
				r, err := p.Call(context.Background(), "state")
				if err != nil || r.Values[0] != 2 {
					t.Fatalf("state=%v %v", r, err)
				}
			}
			r, err := p.Call(context.Background(), "grow")
			if err != nil || uint32(r.Values[0]) != ^uint32(0) {
				t.Fatalf("growth=%v %v", r, err)
			}
			for _, fn := range []string{"trap", "oob"} {
				_, err := p.Call(context.Background(), fn)
				assertCode(t, err, invocation.GuestTrap)
			}
			start := time.Now()
			_, err = p.Call(context.Background(), "loop")
			assertCode(t, err, invocation.Timeout)
			if time.Since(start) > time.Second {
				t.Fatal("runaway survived deadline")
			}
			r, err = p.Call(context.Background(), "state")
			if err != nil || r.Values[0] != 2 {
				t.Fatal("timeout poisoned subsequent instance", err)
			}
			_, _, err = e.Compile(context.Background(), artifact(t, "testdata/too-much-memory.wasm"), Pure)
			assertCode(t, err, invocation.InvalidArtifact)
			for _, path := range []string{"start-trap", "start-loop"} {
				q, _, err := e.Compile(context.Background(), artifact(t, "testdata/"+path+".wasm"), Pure)
				if err != nil {
					t.Fatal(err)
				}
				_, err = q.Call(context.Background(), "run")
				if path == "start-trap" {
					assertCode(t, err, invocation.GuestTrap)
				} else {
					assertCode(t, err, invocation.Timeout)
				}
				q.Close()
			}
		})
	}
}
func TestWASICommand(t *testing.T) {
	t.Setenv("ROOKLET_HOST_SECRET", "never-inherit")
	for _, mode := range []Mode{Interpreter, Compiler} {
		t.Run(string(mode), func(t *testing.T) {
			e := newEngine(t, mode)
			p, _, err := e.Compile(context.Background(), artifact(t, "../../artifacts/engine.wasm"), WASICommand)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			for _, input := range []string{"first", "second", ""} {
				r, err := p.Run(context.Background(), []byte(input))
				if err != nil {
					t.Fatal(err)
				}
				var out struct {
					Input       string
					Calls       int
					Environment []string
					FileDenied  bool
					Args        []string
				}
				if err := json.Unmarshal(r.Stdout, &out); err != nil {
					t.Fatal(err)
				}
				if out.Input != input || out.Calls != 1 || len(out.Environment) != 0 || !out.FileDenied || len(out.Args) != 1 || out.Args[0] != "rooklet-guest" {
					t.Fatalf("unexpected capabilities/state: %+v", out)
				}
			}
			for _, input := range []string{"trap", "exit", "stdout-flood", "stderr-flood"} {
				_, err := p.Run(context.Background(), []byte(input))
				code := invocation.GuestTrap
				if input == "stdout-flood" || input == "stderr-flood" {
					code = invocation.QuotaRejected
				}
				assertCode(t, err, code)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			_, err = p.Run(ctx, []byte("loop"))
			assertCode(t, err, invocation.Timeout)
			_, err = p.Run(context.Background(), make([]byte, MaxInputBytes+1))
			assertCode(t, err, invocation.QuotaRejected)
			if _, err := p.Run(context.Background(), []byte("healthy")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWASIImportValidation(t *testing.T) {
	e := newEngine(t, Interpreter)
	for _, name := range []string{"unknown-wasi", "wrong-wasi", "unknown-import"} {
		p, _, err := e.Compile(context.Background(), artifact(t, "testdata/"+name+".wasm"), WASICommand)
		if p != nil {
			p.Close()
			t.Fatal("accepted invalid WASI")
		}
		assertCode(t, err, invocation.InvalidABI)
	}
}
func TestBoundedWriterBoundary(t *testing.T) {
	w := boundedWriter{ctx: context.Background(), limit: 8}
	n, err := w.Write([]byte("12345678"))
	if n != 8 || err != nil || len(w.data) != 8 || cap(w.data) > 8 {
		t.Fatal(n, err)
	}
	n, err = w.Write([]byte("x"))
	if n != 0 || err == nil || !w.overflow || len(w.data) != 8 {
		t.Fatal(n, err)
	}
	n, err = w.Write(nil)
	if n != 0 || err != nil || !w.overflow {
		t.Fatal("overflow must remain sticky")
	}
}

func TestAllImportKinds(t *testing.T) {
	e := newEngine(t, Interpreter)
	for _, profile := range []Profile{Pure, WASICommand} {
		for _, name := range []string{"import-global", "import-table"} {
			p, _, err := e.Compile(context.Background(), artifact(t, "testdata/"+name+".wasm"), profile)
			if p != nil {
				p.Close()
				t.Fatal("accepted non-function import")
			}
			assertCode(t, err, invocation.InvalidABI)
		}
	}
}

func TestTableStateIsFresh(t *testing.T) {
	for _, mode := range []Mode{Interpreter, Compiler} {
		e := newEngine(t, mode)
		p, _, err := e.Compile(context.Background(), artifact(t, "testdata/behavior.wasm"), Pure)
		if err != nil {
			t.Fatal(err)
		}
		for range 20 {
			r, err := p.Call(context.Background(), "table-state")
			if err != nil || r.Values[0] != 1 {
				t.Fatal(r, err)
			}
		}
		p.Close()
	}
}
