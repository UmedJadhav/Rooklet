package control

import (
	"embed"
	"net/http"
	"strings"
)

//go:embed console/*
var consoleFiles embed.FS

func serveConsole(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != "GET" || (r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/console/")) {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	if path == "" {
		path = "console/index.html"
	}
	b, e := consoleFiles.ReadFile(path)
	if e != nil {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case strings.HasSuffix(path, ".js"):
		w.Header().Set("Content-Type", "text/javascript")
	case strings.HasSuffix(path, ".css"):
		w.Header().Set("Content-Type", "text/css")
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	w.Write(b)
	return true
}

// ConsoleHandler serves only the embedded public UI. It intentionally has no
// management, invocation, credential, or proxy capability: the standalone
// walkthrough process cannot reach or mutate a control plane.
func ConsoleHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serveConsole(w, r) {
			http.NotFound(w, r)
		}
	})
}
