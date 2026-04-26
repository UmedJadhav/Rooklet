package main

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSnapshotScopeAndIdentity(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer scoped" || r.Header.Get("X-Rooklet-Runtime") != "profile" || r.URL.RawQuery != "region=away" {
			t.Error("lost authorized request fields")
		}
		w.Write([]byte(`{"Generation":7}`))
	}))
	defer upstream.Close()
	handler := snapshotHandler(upstream.URL, "endpoint", "worker-away", upstream.Client())
	for _, test := range []struct {
		method, path, peer string
		want               int
	}{
		{"GET", "/worker/snapshot/endpoint?region=away", "worker-away", 200},
		{"GET", "/worker/events/endpoint?region=away", "worker-away", 200},
		{"GET", "/v1/endpoints", "worker-away", 404},
		{"GET", "/worker/snapshot/other", "worker-away", 404},
		{"POST", "/worker/snapshot/endpoint", "worker-away", 404},
		{"GET", "/worker/snapshot/endpoint", "gateway", 404},
		{"GET", "/worker/snapshot/endpoint", "", 404},
	} {
		request := httptest.NewRequest(test.method, test.path, nil)
		if test.peer != "" {
			request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{DNSNames: []string{test.peer}}}}
		}
		request.Header.Set("Authorization", "Bearer scoped")
		request.Header.Set("X-Rooklet-Runtime", "profile")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.want {
			t.Errorf("%s %s peer=%s: %d", test.method, test.path, test.peer, response.Code)
		}
	}
	if calls != 2 {
		t.Fatalf("forbidden request reached control: calls=%d", calls)
	}
}
