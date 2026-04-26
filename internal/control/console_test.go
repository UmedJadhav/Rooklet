package control

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStandaloneConsoleHasNoLiveRoutes(t *testing.T) {
	handler := ConsoleHandler()
	for _, test := range []struct {
		method, path string
		status       int
	}{{"GET", "/", 200}, {"GET", "/console/app.js", 200}, {"GET", "/console/index.css", 200}, {"POST", "/v1/onboard", 404}, {"POST", "/v1/invoke/hello", 404}, {"GET", "/v1/me", 404}, {"GET", "/console/../http.go", 404}} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.status {
			t.Fatalf("%s %s: %d", test.method, test.path, response.Code)
		}
		if test.status == 200 && (!strings.Contains(response.Header().Get("Content-Security-Policy"), "script-src 'self'") || response.Header().Get("Cache-Control") != "no-store") {
			t.Fatal("missing asset security headers")
		}
	}
}
