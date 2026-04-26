//go:build linux

package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/validator"
	"testing"
	"time"
)

func TestRealTenantRuntime(t *testing.T) {
	root, binary, validation, fixture := os.Getenv("ROOKLET_TEST_CGROUP"), os.Getenv("ROOKLET_TEST_EXECUTOR"), os.Getenv("ROOKLET_TEST_VALIDATOR"), os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" || validation == "" {
		t.Skip("real Linux runtime demonstration prerequisites")
	}
	ctx := context.Background()
	data, e := os.ReadFile(filepath.Join(filepath.Dir(fixture), "hostile.wasm"))
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"runtime-executors", "runtime-validators"} {
		dir := filepath.Join(root, name)
		if e = os.Mkdir(dir, 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("+memory +pids +cpu"), 0600); e != nil {
			t.Fatal(e)
		}
		defer os.Remove(dir)
	}
	supervisor, e := executor.New(executor.Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: filepath.Join(root, "runtime-executors"), MemoryBytes: 256 << 20, MaxSlots: 2, PerTenant: 1, Timeout: 5 * time.Second})
	if e != nil {
		t.Fatal(e)
	}
	defer supervisor.Close()
	compiler, e := validator.New(validation, filepath.Join(root, "runtime-validators"), 512<<20, 20*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer compiler.Close(ctx)
	s, sc := service(t)
	s.Executor = supervisor
	s.Validator = compiler
	s.Store.CreateEndpoint(ctx, sc, "endpoint", "endpoint")
	s.Store.CreateVersion(ctx, sc, "config", "config", `{"APP_GREETING":"approved"}`, "config")
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if _, e = s.Store.Allocate(ctx, sc, "code", digest, "code", int64(len(data)), "code"); e != nil {
		t.Fatal(e)
	}
	if e = s.Upload(ctx, sc, "code", bytes.NewReader(data)); e != nil {
		t.Fatal(e)
	}
	if e = s.Finalize(ctx, sc, "code"); e != nil {
		t.Fatal(e)
	}
	release(t, s, sc, "release", "code")
	if _, e = s.Store.Publish(ctx, sc, "endpoint", "release", 0, "publish"); e != nil {
		t.Fatal(e)
	}
	ids, e := identity.Open(filepath.Join(t.TempDir(), "identity.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	ids.Bootstrap(ctx, sc.Tenant, "host-provisioned-test-subject")
	p, _ := ids.Member(ctx, "host-provisioned-test-subject", identity.Scope{Tenant: sc.Tenant, Project: sc.Project})
	token, _ := ids.Issue(ctx, p, "invocation", "endpoint", time.Minute)
	handler, e := NewSecureHTTP(s, ids, nil)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	for i := 0; i < 2; i++ {
		r, _ := http.NewRequest("POST", server.URL+"/v1/invoke/endpoint", bytes.NewBufferString(`{"Method":"GET","EscapedPath":"/env"}`))
		r.Header.Set("Authorization", "Bearer "+token)
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		var out abi.Response
		e = json.NewDecoder(response.Body).Decode(&out)
		response.Body.Close()
		if e != nil || response.StatusCode != 200 || string(out.Body) != "approved//" {
			t.Fatal("actual TLS tenant invocation", out, e)
		}
	}
	if e = ids.Disable(ctx, p); e != nil {
		t.Fatal(e)
	}
	if e = s.SecurityMaintenance(ctx, ids); e != nil {
		t.Fatal(e)
	}
	if _, e = ids.Authenticate(ctx, token); e == nil {
		t.Fatal("deletion retained invocation auth")
	}
	if _, e = s.Store.Artifact(ctx, sc, "code"); e != ErrNotFound {
		t.Fatal("deletion retained metadata", e)
	}
	t.Log("real Linux validation -> immutable release -> TLS scoped invocation -> reused isolated tenant executor -> approved env only -> revocation and actual removal; IdP/KMS not exercised")
}
