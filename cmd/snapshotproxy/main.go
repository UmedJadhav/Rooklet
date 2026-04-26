// snapshotproxy is a test-topology adapter. It exposes only authenticated worker
// snapshot/event reads; mock management remains on the control loopback listener.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"rooklet.local/rooklet/internal/gateway"
	"rooklet.local/rooklet/internal/remote"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	listen := flag.String("listen", "", "dedicated private-host address")
	upstream := flag.String("upstream", "", "loopback HTTPS control origin")
	endpoint := flag.String("endpoint", "", "one authorized endpoint")
	cert := flag.String("cert", "", "server and upstream client certificate")
	key := flag.String("key", "", "private key")
	ca := flag.String("ca", "", "ephemeral CA")
	peer := flag.String("peer", "", "one worker DNS identity")
	flag.Parse()
	if !strings.HasPrefix(*upstream, "https://127.0.0.1:") || *endpoint == "" || strings.ContainsAny(*endpoint, "/?#") || *peer == "" {
		return fmt.Errorf("invalid test snapshot proxy scope")
	}
	serverTLS, err := remote.TLSConfig(*cert, *key, *ca, "", true)
	if err != nil {
		return err
	}
	clientTLS, err := remote.TLSConfig(*cert, *key, *ca, "127.0.0.1", false)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS, MaxConnsPerHost: 4, MaxIdleConns: 4}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	h := snapshotHandler(*upstream, *endpoint, *peer, client)
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	bounded, err := gateway.LimitListener(listener, 16)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: h, TLSConfig: serverTLS, ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: time.Second, MaxHeaderBytes: 8192}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		c, end := context.WithTimeout(context.Background(), 3*time.Second)
		defer end()
		_ = server.Shutdown(c)
		_ = server.Close()
	}()
	err = server.ServeTLS(bounded, *cert, *key)
	stop()
	<-done
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func snapshotHandler(upstream, endpoint, peer string, client *http.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || r.TLS.PeerCertificates[0].VerifyHostname(peer) != nil || r.Method != "GET" || (r.URL.Path != "/worker/snapshot/"+endpoint && r.URL.Path != "/worker/events/"+endpoint) {
			http.Error(w, "not_found", 404)
			return
		}
		call, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(call, "GET", upstream+r.URL.RequestURI(), nil)
		if err != nil {
			http.Error(w, "unavailable", 503)
			return
		}
		request.Header.Set("Authorization", r.Header.Get("Authorization"))
		request.Header.Set("X-Rooklet-Runtime", r.Header.Get("X-Rooklet-Runtime"))
		response, err := client.Do(request)
		if err != nil {
			http.Error(w, "unavailable", 503)
			return
		}
		defer response.Body.Close()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(response.Body, 30<<20))
	})
}
