package remote

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"testing"
	"time"
)

type processRunner struct{ dir, mode string }

func (r processRunner) Invoke(ctx context.Context, _ string, _ executor.Request) (executor.Response, executor.Measurement, error) {
	if r.mode == "during" {
		os.WriteFile(filepath.Join(r.dir, "marker"), []byte("started"), 0600)
		<-ctx.Done()
		return executor.Response{}, executor.Measurement{}, ctx.Err()
	}
	os.WriteFile(filepath.Join(r.dir, "effect"), []byte("one irreversible effect"), 0600)
	return executor.Response{Response: abi.Response{Status: 200}}, executor.Measurement{}, nil
}

// TestWorkerChild is a real separate OS process with TLS and actors. Marker IO is
// a controlled stand-in for an external side effect, not a mock cloud provider.
func TestWorkerChild(t *testing.T) {
	dir := os.Getenv("ROOKLET_REMOTE_TEST_DIR")
	if dir == "" {
		return
	}
	mode := os.Getenv("ROOKLET_REMOTE_TEST_MODE")
	epoch, release, e := HoldEpoch(filepath.Join(dir, "epoch"))
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	var s Snapshot
	b, e := os.ReadFile(filepath.Join(dir, "snapshot"))
	if e != nil {
		t.Fatal(e)
	}
	json.Unmarshal(b, &s)
	cache, _ := NewCache(1, 16<<20)
	if e = cache.Apply(s, time.Now()); e != nil {
		t.Fatal(e)
	}
	worker, e := NewWorker("worker", epoch, cache, processRunner{dir, mode}, 1)
	if e != nil {
		t.Fatal(e)
	}
	if mode == "before" {
		worker.beforeStart = func() { os.WriteFile(filepath.Join(dir, "marker"), []byte("before start"), 0600); select {} }
	}
	if mode == "after" {
		worker.afterExecute = func(net.Conn) {
			os.WriteFile(filepath.Join(dir, "marker"), []byte("after effect before acknowledgment"), 0600)
			select {}
		}
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	// Publish the complete address atomically. WriteFile creates an empty file
	// before writing, which let the parent dial an empty address under race load.
	pending := filepath.Join(dir, "address.pending")
	if e = os.WriteFile(pending, []byte(listener.Addr().String()), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(pending, filepath.Join(dir, "address")); e != nil {
		t.Fatal(e)
	}
	if e = (Server{TLS: config(t, dir, "worker", "", true), Peer: "gateway", MaxConnections: 4, Timeout: 5 * time.Second, Handle: worker.Handle}).Serve(context.Background(), listener); e != nil {
		t.Fatal(e)
	}
}
func awaitFile(t *testing.T, path string) []byte {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		if b, e := os.ReadFile(path); e == nil {
			return b
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("child checkpoint unavailable", path)
	return nil
}
func TestProcessKillFailureWindows(t *testing.T) {
	for _, mode := range []string{"before", "during", "after"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			certificates(t, dir)
			s := fixture(time.Now())
			s.SecurityUntil = time.Now().Add(20 * time.Second).UnixNano()
			b, _ := json.Marshal(s)
			os.WriteFile(filepath.Join(dir, "snapshot"), b, 0600)
			child := exec.Command(os.Args[0], "-test.run=^TestWorkerChild$")
			child.Env = append(os.Environ(), "ROOKLET_REMOTE_TEST_DIR="+dir, "ROOKLET_REMOTE_TEST_MODE="+mode)
			child.Stderr = os.Stderr
			if e := child.Start(); e != nil {
				t.Fatal(e)
			}
			defer func() { child.Process.Kill(); child.Wait() }()
			address := string(awaitFile(t, filepath.Join(dir, "address")))
			cache, _ := NewCache(1, 16<<20)
			cache.Apply(s, time.Now())
			registry, e := NewRegistry(filepath.Join(dir, "registry"), []string{"worker"}, 5*time.Second)
			if e != nil {
				t.Fatal(e)
			}
			defer registry.Close()
			journal, e := OpenJournal(filepath.Join(dir, "journal"), 10)
			if e != nil {
				t.Fatal(e)
			}
			defer journal.Close()
			client := Client{Address: address, TLS: config(t, dir, "gateway", "worker", false), Timeout: 4 * time.Second}
			d := &Dispatcher{Registry: registry, Journal: journal, Cache: cache, Clients: map[string]Client{"worker": client}}
			if e = d.Poll(context.Background(), "worker"); e != nil {
				t.Fatal(e)
			}
			result := make(chan Attempt, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				_, a, _ := d.Invoke(ctx, s, abi.Request{Method: "GET", EscapedPath: "/"})
				result <- a
			}()
			marker := awaitFile(t, filepath.Join(dir, "marker"))
			t.Logf("kill window=%s marker=%s", mode, marker)
			if e = child.Process.Kill(); e != nil {
				t.Fatal(e)
			}
			a := <-result
			if a.State != Unknown || a.DidStart != (mode != "before") {
				t.Fatal(a)
			}
			_, e = os.Stat(filepath.Join(dir, "effect"))
			if (e == nil) != (mode == "after") {
				t.Fatal("unexpected side effect", e)
			}
			child.Wait()
			epoch, close, e := HoldEpoch(filepath.Join(dir, "epoch"))
			if e != nil || epoch != 2 {
				t.Fatal(epoch, e)
			}
			close()
			t.Logf("outcome=%s started=%v restart_epoch=%d no replay", a.State, a.DidStart, epoch)
		})
	}
}
