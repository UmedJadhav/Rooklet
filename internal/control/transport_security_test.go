package control

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/invocation"
	"testing"
	"time"
)

type executorFixture struct {
	failure string
	called  int
	last    executor.Request
	revoked []string
	fail    bool
}

func (e *executorFixture) Invoke(_ context.Context, _ string, in executor.Request) (executor.Response, executor.Measurement, error) {
	e.called++
	e.last = in
	return executor.Response{Error: e.failure, Response: abi.Response{Status: 200, Body: []byte("ran")}, Logs: []byte("tenant log")}, executor.Measurement{}, nil
}
func (e *executorFixture) Revoke(tenant string) error {
	e.revoked = append(e.revoked, tenant)
	if e.fail {
		return ErrBusy
	}
	return nil
}
func clientCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "local-worker-test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, e := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	cert := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "worker"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	leaf, e := x509.CreateCertificate(rand.Reader, cert, ca, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	return tls.Certificate{Certificate: [][]byte{leaf, der}, PrivateKey: key}, pool
}
func TestScopedWorkerAndInvocationTransport(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	s.Executor = &executorFixture{}
	fixture := s.Executor.(*executorFixture)
	s.Store.CreateEndpoint(ctx, sc, "endpoint", "e")
	s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "cfg")
	ready(t, s, sc, "code")
	release(t, s, sc, "release", "code")
	if _, e := s.Store.Publish(ctx, sc, "endpoint", "release", 0, "publish"); e != nil {
		t.Fatal(e)
	}
	ids, e := identity.Open(filepath.Join(t.TempDir(), "identity.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	ids.Bootstrap(ctx, sc.Tenant, "owner")
	p, _ := ids.Member(ctx, "owner", identity.Scope{Tenant: sc.Tenant, Project: sc.Project})
	management, _ := ids.Issue(ctx, p, "management", "", time.Hour)
	invoke, _ := ids.Issue(ctx, p, "invocation", "endpoint", time.Hour)
	grant, _ := ids.Issue(ctx, p, "artifact", "code", time.Minute)
	handler, e := NewSecureHTTP(s, ids, nil)
	if e != nil {
		t.Fatal(e)
	}
	cert, pool := clientCertificate(t)
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pool}
	server.StartTLS()
	defer server.Close()
	workerTransport := server.Client().Transport.(*http.Transport).Clone()
	workerTransport.TLSClientConfig = workerTransport.TLSClientConfig.Clone()
	workerTransport.TLSClientConfig.Certificates = []tls.Certificate{cert}
	worker := &http.Client{Transport: workerTransport}
	defer workerTransport.CloseIdleConnections()
	call := func(client *http.Client, method, path, token, body string, want int) {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+path, bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Tenant-ID", "forged")
		res, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s %s status=%d want=%d", method, path, res.StatusCode, want)
		}
	}
	call(server.Client(), "GET", "/worker/snapshot/endpoint", invoke, "", 404)
	call(worker, "GET", "/worker/snapshot/endpoint", invoke, "", 200)
	call(worker, "GET", "/worker/events/endpoint", invoke, "", 200)
	short, e := ids.Issue(ctx, p, "invocation", "endpoint", 5*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	request, _ := http.NewRequest("GET", server.URL+"/worker/snapshot/endpoint", nil)
	request.Header.Set("Authorization", "Bearer "+short)
	response, e := worker.Do(request)
	if e != nil {
		t.Fatal(e)
	}
	var snapshot struct{ SecurityUntil int64 }
	if e = json.NewDecoder(response.Body).Decode(&snapshot); e != nil {
		t.Fatal(e)
	}
	response.Body.Close()
	if response.StatusCode != 200 || snapshot.SecurityUntil > time.Now().Add(5*time.Second).UnixNano() || snapshot.SecurityUntil < time.Now().UnixNano() {
		t.Fatal("token expiry not propagated", snapshot)
	}

	call(worker, "GET", "/worker/snapshot/another", invoke, "", 404)
	call(worker, "GET", "/worker/snapshot/endpoint", management, "", 404)
	call(worker, "GET", "/worker/snapshot/endpoint", grant, "", 404)
	call(server.Client(), "GET", "/worker/artifacts/code", grant, "", 404)
	call(worker, "GET", "/worker/artifacts/code", grant, "", 200)
	call(worker, "GET", "/worker/artifacts/another", grant, "", 404)
	call(worker, "GET", "/worker/artifacts/code", management, "", 404)
	call(worker, "GET", "/v1/artifacts/code", grant, "", 404)
	if e = ids.Revoke(ctx, p, grant); e != nil {
		t.Fatal(e)
	}
	call(worker, "GET", "/worker/artifacts/code", grant, "", 404)
	call(server.Client(), "POST", "/v1/invoke/endpoint", management, `{"Method":"GET","EscapedPath":"/"}`, 404)
	call(server.Client(), "POST", "/v1/invoke/another", invoke, `{"Method":"GET","EscapedPath":"/"}`, 404)
	call(server.Client(), "POST", "/v1/invoke/endpoint", invoke, `{"Method":"GET","EscapedPath":"/"}`, 200)
	if fixture.called != 1 || fixture.last.Request.Metadata.InvocationID == "" {
		t.Fatal("invocation binding", fixture)
	}
	records, e := s.Store.Records(ctx, sc)
	if e != nil || len(records) != 1 || records[0].Logs != "tenant log" {
		t.Fatal(records, e)
	}
	other, e := s.Store.Records(ctx, Scope{"other", sc.Project})
	if e != nil || len(other) != 0 {
		t.Fatal("cross tenant logs", other, e)
	}
	for _, failure := range []struct {
		code   string
		status int
	}{{"guest_timeout", 504}, {"guest_trap", 502}, {"tenant_quota_exceeded", 429}, {"abi_unsupported", 422}, {"private raw host detail", 500}} {
		fixture.failure = failure.code
		r, _ := http.NewRequest("POST", server.URL+"/v1/invoke/endpoint", bytes.NewBufferString(`{"Method":"GET","EscapedPath":"/"}`))
		r.Header.Set("Authorization", "Bearer "+invoke)
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		var body map[string]string
		e = json.NewDecoder(response.Body).Decode(&body)
		response.Body.Close()
		want := failure.code
		if failure.status == 500 {
			want = "platform_error"
		}
		if e != nil || response.StatusCode != failure.status || body["error"] != want {
			t.Fatal("invocation failure mapping", response.Status, body, e)
		}
	}
	fixture.failure = ""
	call(server.Client(), "POST", "/v1/versions", management, `{"ID":"plaintext","Kind":"secret","Value":"credential"}`, 400)
	if e = ids.Suspend(ctx, p); e != nil {
		t.Fatal(e)
	}
	call(server.Client(), "POST", "/v1/invoke/endpoint", invoke, `{"Method":"GET","EscapedPath":"/"}`, 404)
}
func TestRemovalPagesSurviveFailureAndRestart(t *testing.T) {
	s, _ := service(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "id.db")
	ids, e := identity.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 105; i++ {
		tenant := fmt.Sprintf("remove-%03d", i)
		if e = ids.Bootstrap(ctx, tenant, "owner"); e != nil {
			t.Fatal(e)
		}
		p, _ := ids.Member(ctx, "owner", identity.Scope{Tenant: tenant, Project: "p"})
		if e = ids.Disable(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	blocker := &executorFixture{fail: true}
	s.Executor = blocker
	if e = s.SecurityMaintenance(ctx, ids); e == nil {
		t.Fatal("retirement failure hidden")
	}
	ids.Close()
	ids, e = identity.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	if e = s.SecurityMaintenance(ctx, ids); e == nil {
		t.Fatal("retirement failure hidden on later page")
	}
	seen := map[string]bool{}
	for _, tenant := range blocker.revoked {
		seen[tenant] = true
	}
	if len(seen) != 105 {
		t.Fatal("failed first page starved later tenants", len(seen))
	}
	blocker.fail = false
	for range 3 {
		if e = s.SecurityMaintenance(ctx, ids); e != nil {
			t.Fatal(e)
		}
	}
	var n int
	if e = s.Store.db.QueryRow("SELECT count(*) FROM tenant_removals WHERE status='removed'").Scan(&n); e != nil || n != 105 {
		t.Fatal("removal completion", n, e)
	}
	pending, e := ids.DisabledTenants(ctx)
	if e != nil || len(pending) != 0 {
		t.Fatal("acknowledged tenants still occupy page", pending, e)
	}
}

type barrierExecutor struct{ entered, release chan struct{} }

func (b *barrierExecutor) Invoke(context.Context, string, executor.Request) (executor.Response, executor.Measurement, error) {
	close(b.entered)
	<-b.release
	return executor.Response{Response: abi.Response{Status: 200}, Logs: []byte("late customer data")}, executor.Measurement{}, nil
}
func (b *barrierExecutor) Revoke(string) error { return nil }
func TestDeletedTenantCannotResurrectLogs(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	s.Store.CreateEndpoint(ctx, sc, "endpoint", "endpoint")
	s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config")
	ready(t, s, sc, "code")
	release(t, s, sc, "release", "code")
	r, e := s.Store.Release(ctx, sc, "release")
	if e != nil {
		t.Fatal(e)
	}
	barrier := &barrierExecutor{entered: make(chan struct{}), release: make(chan struct{})}
	s.Executor = barrier
	done := make(chan error, 1)
	go func() { _, e := s.execute(ctx, sc, r, abi.Request{Method: "GET", EscapedPath: "/"}); done <- e }()
	<-barrier.entered
	if e = s.RemoveTenant(ctx, sc.Tenant); e != nil {
		t.Fatal(e)
	}
	close(barrier.release)
	if e = <-done; e != ErrNotFound {
		t.Fatal("late completion returned removed tenant data", e)
	}
	records, e := s.Store.Records(ctx, sc)
	if e != nil || len(records) != 0 {
		t.Fatal("logs resurrected", records, e)
	}
}

func TestSafeInvocationFailureCodes(t *testing.T) {
	for _, tc := range []struct {
		code   invocation.Code
		status int
	}{{invocation.Timeout, 504}, {invocation.GuestTrap, 502}, {invocation.QuotaRejected, 429}, {invocation.InvalidABI, 422}, {invocation.PlatformError, 500}} {
		t.Run(string(tc.code), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply(w, nil, &invocation.Error{Code: tc.code, Cause: fmt.Errorf("private host secret path")})
			}))
			defer server.Close()
			response, e := server.Client().Get(server.URL)
			if e != nil {
				t.Fatal(e)
			}
			defer response.Body.Close()
			var body map[string]string
			if e = json.NewDecoder(response.Body).Decode(&body); e != nil || response.StatusCode != tc.status || body["error"] != string(tc.code) {
				t.Fatal(response.Status, body, e)
			}
		})
	}
}

func TestVerifiedProviderSessionAdministration(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	ids, e := identity.Open(filepath.Join(t.TempDir(), "id.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer ids.Close()
	ids.Bootstrap(ctx, sc.Tenant, "subject")
	// Local TLS fixture only: real maintained-provider evidence is separately gated.
	providerServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"active":true,"sub":"subject","iss":"https://fixed-issuer","aud":"rooklet-management","exp":%d}`, time.Now().Add(time.Minute).Unix())
	}))
	defer providerServer.Close()
	provider := &identity.Provider{Endpoint: providerServer.URL, Issuer: "https://fixed-issuer", ClientID: "client", ClientSecret: "secret", Client: providerServer.Client()}
	handler, e := NewSecureHTTP(s, ids, provider)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	for _, operation := range []struct{ method, path, body string }{{"PUT", "/v1/members", `{"Subject":"viewer","Role":"viewer"}`}, {"DELETE", "/v1/tenant", `{}`}} {
		r, _ := http.NewRequest(operation.method, server.URL+operation.path, bytes.NewBufferString(operation.body))
		r.Header.Set("Authorization", "Bearer provider-token")
		r.Header.Set("X-Tenant-ID", sc.Tenant)
		r.Header.Set("X-Project-ID", sc.Project)
		res, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(operation.path, res.Status)
		}
	}
	if _, e = ids.Member(ctx, "subject", identity.Scope{Tenant: sc.Tenant, Project: sc.Project}); e != identity.ErrDenied {
		t.Fatal("provider session retained deleted authority", e)
	}
}
