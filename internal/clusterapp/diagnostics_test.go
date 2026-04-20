package clusterapp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/remote"
)

type stalledWriter struct {
	entered, release chan struct{}
	once             sync.Once
	calls            atomic.Int32
}

func (w *stalledWriter) Write(b []byte) (int, error) {
	w.calls.Add(1)
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(b), nil
}
func TestStalledDiagnosticsCannotHoldRequestsOrSlots(t *testing.T) {
	writer := &stalledWriter{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(writer.release)
	diagnostics, e := NewDiagnostics(writer, 2)
	if e != nil {
		t.Fatal(e)
	}
	diagnostics.Offer(Diagnostic{State: remote.Succeeded})
	<-writer.entered
	baseline := runtime.NumGoroutine()
	now := time.Now()
	wasm := []byte("fixture")
	token := "configured-token"
	cache, _ := remote.NewCache(1, 16<<20)
	e = cache.Apply(remote.Snapshot{Tenant: "tenant", Project: "project", Endpoint: "endpoint", Release: "release", Digest: fmt.Sprintf("%x", sha256.Sum256(wasm)), CredentialHash: remote.CredentialHash(token), Generation: 1, RouteUntil: now.Add(time.Minute).UnixNano(), SecurityUntil: now.Add(20 * time.Second).UnixNano(), Wasm: wasm}, now)
	if e != nil {
		t.Fatal(e)
	}
	journal, e := remote.OpenJournal(filepath.Join(t.TempDir(), "journal"), 10)
	if e != nil {
		t.Fatal(e)
	}
	defer journal.Close()
	dispatcher := &dispatchCount{}
	handler := invocationHandler(Config{Tenant: "tenant", Project: "project", Endpoint: "endpoint"}, cache, dispatcher, journal, diagnostics, func() time.Time { return now })
	// More than eight sequential requests prove slots are released while the sink
	// remains blocked. A single bounded helper lets a regression fail by deadline.
	completed := make(chan error, 1)
	go func() {
		for i := 0; i < 100; i++ {
			request := httptest.NewRequest("POST", "/invoke", strings.NewReader(`{"Method":"GET","EscapedPath":"/"}`))
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != 200 {
				completed <- fmt.Errorf("request %d: status %d", i, response.Code)
				return
			}
		}
		completed <- nil
	}()
	select {
	case e := <-completed:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled diagnostics blocked invocation")
	}
	for i := 0; i < 10000; i++ {
		diagnostics.Offer(Diagnostic{State: remote.Succeeded})
	}
	if writer.calls.Load() != 1 || len(diagnostics.queue) != 2 || diagnostics.Dropped() < 10098 {
		t.Fatal("sink ownership/bound", writer.calls.Load(), len(diagnostics.queue), diagnostics.Dropped())
	}
	if growth := runtime.NumGoroutine() - baseline; growth > 4 {
		t.Fatal("goroutines grew with events", growth)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if e = diagnostics.Close(closeCtx); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("uninterruptible writer shutdown", e)
	}
	before := diagnostics.Dropped()
	diagnostics.Offer(Diagnostic{State: remote.Succeeded})
	if diagnostics.Dropped() != before+1 {
		t.Fatal("closed sink accepted event")
	}
}
func TestDiagnosticsReclaimedAfterWriterReturns(t *testing.T) {
	writer := &stalledWriter{entered: make(chan struct{}), release: make(chan struct{})}
	diagnostics, _ := NewDiagnostics(writer, 2)
	diagnostics.Offer(Diagnostic{State: remote.Succeeded})
	<-writer.entered
	diagnostics.Offer(Diagnostic{State: remote.Succeeded})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if diagnostics.Close(ctx) != context.Canceled {
		t.Fatal("shutdown did not terminate caller wait")
	}
	close(writer.release)
	timeout, finish := context.WithTimeout(context.Background(), time.Second)
	defer finish()
	if e := diagnostics.Close(timeout); e != nil {
		t.Fatal(e)
	}
	if diagnostics.Dropped() != 1 || writer.calls.Load() != 1 {
		t.Fatal("shutdown flushed queued diagnostics", diagnostics.Dropped(), writer.calls.Load())
	}
}
