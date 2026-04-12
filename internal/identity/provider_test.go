package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestProviderFailClosed(t *testing.T) {
	body := ""
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "client" || p != "secret" {
			t.Error("client auth")
		}
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	p := Provider{Endpoint: server.URL, Issuer: "https://issuer", ClientID: "client", ClientSecret: "secret", Client: server.Client()}
	for _, bad := range []string{`{}`, `{"active":false}`, `{"active":true,"sub":"user","iss":"wrong","aud":"rooklet-management","exp":9999999999}`, `{"active":true,"sub":"user","iss":"https://issuer","aud":"another","exp":9999999999}`} {
		body = bad
		if _, e := p.Subject(context.Background(), "token"); e != ErrDenied {
			t.Fatal("accepted", bad)
		}
	}
	body = fmt.Sprintf(`{"active":true,"sub":"user","iss":"https://issuer","aud":["rooklet-management"],"exp":%d}`, time.Now().Add(time.Minute).Unix())
	if sub, e := p.Subject(context.Background(), "token"); e != nil || sub != "user" {
		t.Fatal(sub, e)
	}
}

// This opt-in test contacts a real maintained identity service; unit TLS fixtures
// above are deliberately not represented as provider integration evidence.
func TestKeycloakIntegration(t *testing.T) {
	endpoint := os.Getenv("ROOKLET_IDP_INTROSPECTION")
	if endpoint == "" {
		t.Skip("real Keycloak prerequisite")
	}
	p := Provider{Endpoint: endpoint, Issuer: os.Getenv("ROOKLET_IDP_ISSUER"), ClientID: os.Getenv("ROOKLET_IDP_CLIENT"), ClientSecret: os.Getenv("ROOKLET_IDP_SECRET"), Client: http.DefaultClient}
	sub, e := p.Subject(context.Background(), os.Getenv("ROOKLET_IDP_TOKEN"))
	if e != nil || sub == "" {
		t.Fatal("provider rejected legitimate access token", e)
	}
	if expected := os.Getenv("ROOKLET_IDP_EXPECTED_SUBJECT"); expected != "" {
		if sub != expected {
			t.Fatal("provider subject differs from configured expected subject")
		}
	} else {
		t.Log("expected subject not configured; positive oracle checks valid nonempty subject only")
	}
	observer := &inactiveObserver{transport: http.DefaultTransport}
	p.Client = &http.Client{Transport: observer}
	if _, e = p.Subject(context.Background(), "invalid-token"); e != ErrDenied {
		t.Fatal("provider accepted invalid token")
	}
	if !observer.inactive || observer.calls != 1 {
		t.Fatal("invalid-token call lacked a successful bounded HTTPS introspection response with explicit active=false")
	}
	t.Log("actual Keycloak token accepted; invalid token returned HTTPS 200 with active=false and Subject denied it")
}

func TestProviderDependencyBounds(t *testing.T) {
	redirected := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
		case "/target":
			redirected = true
		case "/large":
			w.Write(bytes.Repeat([]byte("x"), 65537))
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		}
	}))
	defer server.Close()
	p := Provider{Issuer: "https://issuer", ClientID: "client", ClientSecret: "secret", Client: server.Client()}
	for _, path := range []string{"/redirect", "/large", "/slow"} {
		p.Endpoint = server.URL + path
		start := time.Now()
		if _, e := p.Subject(context.Background(), "token"); e != ErrDenied {
			t.Fatal("dependency failed open", path, e)
		}
		if time.Since(start) > 4*time.Second {
			t.Fatal("unbounded provider wait")
		}
	}
	if redirected {
		t.Fatal("provider credentials followed redirect")
	}
}

// Test-only observer uses the same single Subject call. It never logs/retains
// provider bodies or credentials, and cannot treat dependency failure as denial.
type inactiveObserver struct {
	transport http.RoundTripper
	inactive  bool
	calls     int
}

func (o *inactiveObserver) RoundTrip(request *http.Request) (*http.Response, error) {
	o.calls++
	response, err := o.transport.RoundTrip(request)
	if err != nil {
		return response, err
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	var out struct {
		Active *bool `json:"active"`
	}
	o.inactive = request.URL.Scheme == "https" && response.TLS != nil && response.StatusCode == http.StatusOK && len(data) <= 65536 && json.Unmarshal(data, &out) == nil && out.Active != nil && !*out.Active
	return response, nil
}
func TestInactiveProviderOracle(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       bool
	}{
		{"inactive", `{"active":false}`, 200, true},
		{"absent", `{}`, 200, false},
		{"null", `{"active":null}`, 200, false},
		{"active", `{"active":true}`, 200, false},
		{"malformed", `no`, 200, false},
		{"outage", `{"active":false}`, 503, false},
		{"oversize", string(bytes.Repeat([]byte(" "), 65537)) + `{"active":false}`, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
			defer server.Close()
			observer := &inactiveObserver{transport: server.Client().Transport}
			p := Provider{Endpoint: server.URL, Issuer: "https://issuer", Client: &http.Client{Transport: observer}}
			if _, err := p.Subject(context.Background(), "invalid-token"); err != ErrDenied {
				t.Fatal("Subject did not fail closed")
			}
			if observer.inactive != tc.want || observer.calls != 1 {
				t.Fatal("incorrect provider outcome classification")
			}
		})
	}
}

type failedIntrospection struct{ err error }

func (f failedIntrospection) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }
func TestInactiveOracleRejectsTransportFailure(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, errors.New("transport unavailable")} {
		observer := &inactiveObserver{transport: failedIntrospection{err: err}}
		p := Provider{Endpoint: "https://provider.example/introspect", Issuer: "https://provider.example", Client: &http.Client{Transport: observer}}
		if _, err := p.Subject(context.Background(), "invalid-token"); err != ErrDenied {
			t.Fatal("transport did not fail closed")
		}
		if observer.inactive || observer.calls != 1 {
			t.Fatal("transport error counted as inactive token")
		}
	}
}
