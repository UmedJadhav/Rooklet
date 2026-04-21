package command

import (
	"bytes"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestAPIClientTLSAndRedirect(t *testing.T) {
	var reached bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private" || r.Header.Get("X-Tenant-ID") != "tenant" {
			t.Error("missing scope")
		}
		if r.URL.Path == "/v1/redirect" {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if e := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("ROOKLET_URL", server.URL)
	t.Setenv("ROOKLET_CA", path)
	t.Setenv("ROOKLET_TOKEN", "private")
	t.Setenv("ROOKLET_TENANT", "tenant")
	var out, err bytes.Buffer
	if status := api([]string{"GET", "/v1/projects"}, &out, &err); status != 0 {
		t.Fatal(status, err.String())
	}
	if status := api([]string{"GET", "/v1/redirect"}, &out, &err); status != 1 || reached {
		t.Fatal("redirect forwarded credential", status, reached)
	}
	if status := api([]string{"GET", "https://example.invalid"}, &out, &err); status != 2 {
		t.Fatal(status)
	}
}
