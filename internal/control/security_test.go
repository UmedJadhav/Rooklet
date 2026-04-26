package control

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/identity"
)

func TestSecureTenantRoutes(t *testing.T) {
	s, a := service(t)
	s.Validator = &previewSpy{status: 200}
	ctx := context.Background()
	b := Scope{Tenant: "other", Project: a.Project}
	if e := s.Store.BootstrapTenant(ctx, b.Tenant); e != nil {
		t.Fatal(e)
	}
	if e := s.Store.CreateProject(ctx, b, "p"); e != nil {
		t.Fatal(e)
	}
	if e := s.Store.CreateEndpoint(ctx, a, "endpoint", "ep"); e != nil {
		t.Fatal(e)
	}
	if e := s.Store.CreateVersion(ctx, a, "config", "config", "{}", "cfg"); e != nil {
		t.Fatal(e)
	}
	ready(t, s, a, "code")
	release(t, s, a, "release", "code")
	ids, e := identity.Open(filepath.Join(t.TempDir(), "identity.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	for _, sc := range []Scope{a, b} {
		if e = ids.Bootstrap(ctx, sc.Tenant, "owner-"+sc.Tenant); e != nil {
			t.Fatal(e)
		}
	}
	pa, _ := ids.Member(ctx, "owner-"+a.Tenant, identity.Scope{Tenant: a.Tenant, Project: a.Project})
	pb, _ := ids.Member(ctx, "owner-"+b.Tenant, identity.Scope{Tenant: b.Tenant, Project: b.Project})
	at, _ := ids.Issue(ctx, pa, "management", "", time.Hour)
	bt, _ := ids.Issue(ctx, pb, "management", "", time.Hour)
	invoke, _ := ids.Issue(ctx, pa, "invocation", "endpoint", time.Hour)
	handler, e := NewSecureHTTP(s, ids, nil)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	call := func(method, path, token, body string, want int) {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+path, bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Tenant-ID", a.Tenant)
		r.Header.Set("X-Project-ID", a.Project)
		r.Header.Set("Idempotency-Key", "negative")
		res, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d want %d", method, path, res.StatusCode, want)
		}
	}
	for _, path := range []string{"/v1/endpoints/endpoint", "/v1/artifacts/code", "/v1/artifacts/code/bytes", "/v1/releases/release"} {
		call("GET", path, at, "", 200)
		call("GET", path, bt, "", 404)
		call("GET", path, invoke, "", 404)
	}
	for _, route := range []struct{ method, path, body string }{{"POST", "/v1/releases/release/preview", `{"Method":"GET","EscapedPath":"/"}`}, {"POST", "/v1/artifacts/code/finalize", `{}`}, {"PUT", "/v1/artifacts/code/bytes", `anything`}, {"DELETE", "/v1/releases/release", `{}`}, {"PUT", "/v1/endpoints/endpoint/active", `{"Release":"release","Expected":0}`}} {
		call(route.method, route.path, bt, route.body, 404)
	}
	// Unsupported future products are fail-closed, not empty fake tenant data.
	for _, path := range []string{"/v1/billing", "/v1/secrets/config"} {
		call("GET", path, bt, "", 404)
	}
	if e = ids.SetMember(ctx, pa, "developer", "developer"); e != nil {
		t.Fatal(e)
	}
	dev, _ := ids.Member(ctx, "developer", pa.Scope)
	dt, _ := ids.Issue(ctx, dev, "management", "", time.Hour)
	call("PUT", "/v1/members", at, `{"Subject":"attacker","Role":"owner"}`, 404)
	call("PUT", "/v1/members", dt, `{"Subject":"attacker","Role":"owner"}`, 404)
	if e = ids.SetMember(ctx, pa, "developer", "viewer"); e != nil {
		t.Fatal(e)
	}
	call("GET", "/v1/endpoints/endpoint", dt, "", 200)
	call("POST", "/v1/endpoints", dt, `{"ID":"new"}`, 404)
	if e = ids.Disable(ctx, pa); e != nil {
		t.Fatal(e)
	}
	call("GET", "/v1/endpoints/endpoint", at, "", 404)
	plain := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://localhost/v1/endpoints", nil)
	r.Header.Set("Authorization", "Bearer "+bt)
	handler.ServeHTTP(plain, r)
	if plain.Code != 404 {
		t.Fatal("cleartext accepted")
	}
}

func TestPersistentEndpointQuota(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("endpoint-%d", i)
		if e := s.Store.CreateEndpoint(ctx, sc, id, id); e != nil {
			t.Fatal(i, e)
		}
	}
	if e := s.Store.CreateEndpoint(ctx, sc, "over", "over"); !errors.Is(e, ErrBusy) {
		t.Fatal("quota", e)
	}
	if e := s.Store.CreateEndpoint(ctx, sc, "endpoint-0", "endpoint-0"); e != nil {
		t.Fatal("idempotent replay consumed quota", e)
	}
	var n int
	if e := s.Store.db.QueryRow("SELECT count(*) FROM endpoints WHERE tenant=?", sc.Tenant).Scan(&n); e != nil || n != 100 {
		t.Fatal(n, e)
	}
}
