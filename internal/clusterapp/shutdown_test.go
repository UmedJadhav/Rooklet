package clusterapp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/remote"
)

type cancelledDispatch struct {
	entered chan struct{}
	stopped chan error
}

func (d cancelledDispatch) Invoke(ctx context.Context, _ remote.Snapshot, _ abi.Request) (abi.Response, remote.Attempt, error) {
	close(d.entered)
	<-ctx.Done()
	d.stopped <- ctx.Err()
	return abi.Response{}, remote.Attempt{State: remote.Unknown}, remote.ErrUnknown
}

func TestGatewayRootCancellationInterruptsAdmittedDispatch(t *testing.T) {
	now := time.Now()
	wasm := []byte("fixture")
	token := "configured-token"
	cache, _ := remote.NewCache(1, 16<<20)
	if err := cache.Apply(remote.Snapshot{Tenant: "tenant", Project: "project", Endpoint: "endpoint", Release: "release", Digest: fmt.Sprintf("%x", sha256.Sum256(wasm)), CredentialHash: remote.CredentialHash(token), Generation: 1, RouteUntil: now.Add(time.Minute).UnixNano(), SecurityUntil: now.Add(20 * time.Second).UnixNano(), Wasm: wasm}, now); err != nil {
		t.Fatal(err)
	}
	journal, err := remote.OpenJournal(filepath.Join(t.TempDir(), "journal"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	diagnostics, err := NewDiagnostics(io.Discard, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer diagnostics.Close(context.Background())
	dispatch := cancelledDispatch{make(chan struct{}), make(chan error, 1)}
	handler := invocationHandler(Config{Tenant: "tenant", Project: "project", Endpoint: "endpoint"}, cache, dispatch, journal, diagnostics, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := newGatewayHTTPServer(ctx, handler)
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	finished := make(chan error, 1)
	go func() {
		request, _ := http.NewRequest("POST", "http://"+listener.Addr().String()+"/invoke", strings.NewReader(`{"Method":"GET","EscapedPath":"/"}`))
		request.Header.Set("Authorization", "Bearer "+token)
		client := &http.Client{Timeout: 2 * time.Second}
		response, err := client.Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode != 503 {
				err = fmt.Errorf("status %d", response.StatusCode)
			}
		}
		finished <- err
	}()
	select {
	case <-dispatch.entered:
	case <-time.After(time.Second):
		t.Fatal("dispatch not entered")
	}
	cancel()
	select {
	case err := <-dispatch.stopped:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown left admitted dispatch running")
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("handler did not finish")
	}
	shutdown, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := server.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != http.ErrServerClosed {
		t.Fatal(err)
	}
}
