package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"rooklet.local/rooklet/abi"
	"strings"
	"testing"
	"time"
)

func TestManagementScopeBoundsAndErrors(t *testing.T) {
	s, sc := service(t)
	token := strings.Repeat("x", 32)
	h, e := NewHTTP(s, sc, token)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	call := func(method, path, key, auth string, body []byte, want int) {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("X-Tenant-ID", "attacker")
		res, e := server.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != want || res.Header.Get("X-Correlation-ID") == "" {
			t.Fatal(res.Status, res.Header)
		}
	}
	call("POST", "/v1/endpoints", "create", "Bearer "+token, []byte(`{"ID":"endpoint"}`), 200)
	if _, e = s.Store.Endpoint(context.Background(), sc, "endpoint"); e != nil {
		t.Fatal(e)
	}
	call("POST", "/v1/endpoints", "create", "Bearer "+token, []byte(`{"ID":"other"}`), 409)
	call("GET", "/v1/endpoints", "", "", nil, 404)
	call("GET", "/v1/endpoints?limit=101", "", "Bearer "+token, nil, 400)
	call("POST", "/v1/endpoints", "bad", "Bearer "+token, []byte(`{"ID":"bad","Tenant":"attacker"}`), 400)
	data := []byte("data")
	payload, _ := json.Marshal(map[string]any{"ID": "artifact", "Digest": fmt.Sprintf("%x", sha256.Sum256(data)), "Kind": "code", "Size": len(data)})
	call("POST", "/v1/artifacts", "allocate", "Bearer "+token, payload, 200)
	call("PUT", "/v1/artifacts/artifact/bytes", "", "Bearer "+token, append(data, '!'), 400)
	call("GET", "/v1/artifacts/missing/bytes", "", "Bearer "+token, nil, 404)
}

type previewSpy struct {
	request abi.Request
	calls   int
	status  int
}

func (p *previewSpy) Validate(context.Context, []byte) error { return nil }
func (p *previewSpy) Run(_ context.Context, _ string, input []byte) ([]byte, error) {
	p.calls++
	var in struct {
		Wasm    []byte
		Request abi.Request
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	p.request = in.Request
	return json.Marshal(abi.Response{Status: p.status, Body: []byte("preview")})
}
func TestPreviewReplacesForgedMetadataAndValidatesBeforeCompile(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	if e := s.Store.CreateEndpoint(ctx, sc, "endpoint", "e"); e != nil {
		t.Fatal(e)
	}
	if e := s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "c"); e != nil {
		t.Fatal(e)
	}
	ready(t, s, sc, "code")
	release(t, s, sc, "release", "code")
	spy := &previewSpy{status: 201}
	s.Validator = spy
	request := abi.Request{Method: "POST", EscapedPath: "/echo", Metadata: abi.Metadata{InvocationID: "forged", DeadlineUnixMilli: 9223372036854775807}}
	before := time.Now()
	out, e := s.Preview(ctx, sc, "release", request)
	if e != nil || out.Status != 201 {
		t.Fatal(out, e)
	}
	if spy.request.Metadata.InvocationID == "forged" || spy.request.Metadata.InvocationID == "" || spy.request.Metadata.DeadlineUnixMilli > before.Add(35*time.Second).UnixMilli()+10 {
		t.Fatal(spy.request.Metadata)
	}
	request.Method = "BAD METHOD"
	if _, e = s.Preview(ctx, sc, "release", request); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if spy.calls != 1 {
		t.Fatal("invalid envelope reached compiler")
	}
	request.Method = "POST"
	spy.status = 1000
	if _, e = s.Preview(ctx, sc, "release", request); !errors.Is(e, ErrInvalidArtifact) {
		t.Fatal("unvalidated helper response", e)
	}
}
