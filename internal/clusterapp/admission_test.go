package clusterapp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/remote"
)

type dispatchCount struct{ calls int }

func (d *dispatchCount) Invoke(context.Context, remote.Snapshot, abi.Request) (abi.Response, remote.Attempt, error) {
	d.calls++
	return abi.Response{Status: 200}, remote.Attempt{State: remote.Succeeded}, nil
}
func TestDurableTenantQuotaBeforeDispatch(t *testing.T) {
	now := time.Now()
	quotaTime := time.Unix(1800000000, 0)
	wasm := []byte("immutable")
	token := "configured-token"
	snapshot := remote.Snapshot{Tenant: "tenant", Project: "project", Endpoint: "endpoint", Release: "release", Digest: fmt.Sprintf("%x", sha256.Sum256(wasm)), CredentialHash: remote.CredentialHash(token), Generation: 1, RouteUntil: now.Add(time.Minute).UnixNano(), SecurityUntil: now.Add(20 * time.Second).UnixNano(), Wasm: wasm}
	cache, _ := remote.NewCache(1, 16<<20)
	if e := cache.Apply(snapshot, now); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "journal")
	journal, e := remote.OpenJournal(path, 10)
	if e != nil {
		t.Fatal(e)
	}
	diagnostics, _ := NewDiagnostics(io.Discard, 1)
	defer diagnostics.Close(context.Background())
	dispatcher := &dispatchCount{}
	config := Config{Tenant: "tenant", Project: "project", Endpoint: "endpoint"}
	handler := invocationHandler(config, cache, dispatcher, journal, diagnostics, func() time.Time { return quotaTime })
	call := func(credential string) int {
		t.Helper()
		request := httptest.NewRequest("POST", "/invoke", strings.NewReader(`{"Method":"GET","EscapedPath":"/"}`))
		request.Header.Set("Authorization", "Bearer "+credential)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	if code := call("wrong"); code != 403 {
		t.Fatal(code)
	}
	for i := 1; i <= remote.InvocationRate; i++ {
		if code := call(token); code != 200 {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	if code := call(token); code != 429 || dispatcher.calls != 120 {
		t.Fatal("over limit dispatched", code, dispatcher.calls)
	}
	if e = journal.Close(); e != nil {
		t.Fatal(e)
	}
	journal, e = remote.OpenJournal(path, 10)
	if e != nil {
		t.Fatal(e)
	}
	defer journal.Close()
	handler = invocationHandler(config, cache, dispatcher, journal, diagnostics, func() time.Time { return quotaTime })
	if code := call(token); code != 429 || dispatcher.calls != 120 {
		t.Fatal("restart reset quota", code, dispatcher.calls)
	}
	quotaTime = quotaTime.Add(-time.Minute)
	if code := call(token); code != 429 {
		t.Fatal("clock rollback reset quota", code)
	}
	quotaTime = quotaTime.Add(2 * time.Minute)
	if code := call(token); code != 200 || dispatcher.calls != 121 {
		t.Fatal("next window", code, dispatcher.calls)
	}
	if e = journal.AdmitTenant(context.Background(), "other", quotaTime); e != remote.ErrRateLimit {
		t.Fatal("tenant binding changed", e)
	}
	journal.Close()
	if code := call(token); code != 503 || dispatcher.calls != 121 {
		t.Fatal("storage failure dispatched", code, dispatcher.calls)
	}
}
