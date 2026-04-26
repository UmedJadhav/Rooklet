package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"rooklet.local/rooklet/internal/identity"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCustomerOnboarding(t *testing.T) {
	s, _ := service(t)
	ids, e := identity.Open(filepath.Join(t.TempDir(), "ids.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	config, _ := json.Marshal(map[string]string{a: "alice", b: "bob"})
	provider, e := identity.NewMockProvider(string(config))
	if e != nil {
		t.Fatal(e)
	}
	h, e := NewSecureHTTP(s, ids, provider)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewTLSServer(h)
	defer server.Close()
	call := func(method, path, token, tenant, body string, want int) []byte {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+path, bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Tenant-ID", tenant)
		r.Header.Set("X-Project-ID", "default")
		r.Header.Set("Idempotency-Key", "test")
		res, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, data)
		}
		return data
	}
	var sc Scope
	json.Unmarshal(call("POST", "/v1/onboard", a, "", "{}", 200), &sc)
	if sc.Tenant == "" {
		t.Fatal("missing scope")
	}
	call("POST", "/v1/onboard", a, "", "{}", 200)
	call("POST", "/v1/onboard", a, "", `{"Tenant":"stolen"}`, 400)
	call("POST", "/v1/projects", a, sc.Tenant, `{"ID":"second"}`, 200)
	call("POST", "/v1/projects", a, sc.Tenant, `{"ID":"second"}`, 200)
	call("GET", "/v1/projects", b, sc.Tenant, "", 404)
	call("POST", "/v1/onboard", b, "", "{}", 200)
	if strings.Contains(string(call("GET", "/v1/organizations", b, "", "", 200)), sc.Tenant) {
		t.Fatal("cross tenant discovery")
	}
	// Identity-only crash window is repaired by retrying the same onboarding.
	bob, e := ids.Onboard(context.Background(), "bob")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Store.db.Exec("DELETE FROM idempotency WHERE tenant=?; DELETE FROM projects WHERE tenant=?", bob, bob); e != nil {
		t.Fatal(e)
	}
	call("POST", "/v1/onboard", b, "", "{}", 200)
	projects, e := s.Store.Projects(context.Background(), bob)
	if e != nil || len(projects) != 1 || projects[0] != "default" {
		t.Fatalf("repair: %v %v", projects, e)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tenant, e := ids.Onboard(context.Background(), "bob")
			if e != nil || tenant != bob {
				t.Errorf("concurrent onboard: %s %v", tenant, e)
			}
		}()
	}
	wg.Wait()
	orgs, e := ids.Organizations(context.Background(), "bob")
	if e != nil || len(orgs) != 1 {
		t.Fatalf("organizations: %v %v", orgs, e)
	}
	p, e := ids.Member(context.Background(), "alice", identity.Scope{Tenant: sc.Tenant, Project: "default"})
	if e != nil {
		t.Fatal(e)
	}
	key, e := ids.Issue(context.Background(), p, "management", "", time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	call("POST", "/v1/onboard", key, "", "{}", 404)
	call("POST", "/v1/projects", key, sc.Tenant, `{"ID":"forbidden"}`, 404)
	if e = ids.Disable(context.Background(), p); e != nil {
		t.Fatal(e)
	}
	call("POST", "/v1/onboard", a, "", "{}", 404)
}
func TestOperatorEmergencyIsNotTenantAuthority(t *testing.T) {
	s, sc := service(t)
	ids, e := identity.Open(filepath.Join(t.TempDir(), "ids.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	ctx := context.Background()
	if e = ids.Bootstrap(ctx, sc.Tenant, "owner"); e != nil {
		t.Fatal(e)
	}
	p, _ := ids.Member(ctx, "owner", identity.Scope{Tenant: sc.Tenant, Project: sc.Project})
	token, e := ids.Issue(ctx, p, "management", "", time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	h, e := NewSecureHTTP(s, ids, nil)
	if e != nil {
		t.Fatal(e)
	}
	h.OperatorToken = strings.Repeat("o", 32)
	server := httptest.NewTLSServer(h)
	defer server.Close()
	for _, test := range []struct {
		token string
		want  int
	}{{token, 404}, {h.OperatorToken, 200}} {
		r, _ := http.NewRequest("POST", server.URL+"/operator/emergency", strings.NewReader(`{"Stopped":true}`))
		r.Header.Set("Authorization", "Bearer "+test.token)
		res, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode != test.want {
			t.Fatal(res.StatusCode)
		}
	}
	var stopped bool
	if e = s.Store.db.QueryRow("SELECT stopped FROM usage_switch WHERE id=1").Scan(&stopped); e != nil || !stopped {
		t.Fatal(stopped, e)
	}
}
