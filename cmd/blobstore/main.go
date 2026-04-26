package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/gateway"
	"rooklet.local/rooklet/internal/remote"
	"time"
)

func main() {
	dir := flag.String("dir", "", "exclusive object directory")
	addr := flag.String("listen", "127.0.0.1:8091", "private listen address")
	cert := flag.String("tls-cert", "", "optional replica mTLS certificate")
	key := flag.String("tls-key", "", "optional replica mTLS key")
	ca := flag.String("client-ca", "", "required replica client CA with TLS")
	flag.Parse()
	s, e := blob.NewServer(*dir, os.Getenv("ROOKLET_BLOB_TOKEN"))
	if e != nil {
		fmt.Fprintln(os.Stderr, "blob startup failed")
		os.Exit(1)
	}
	defer s.Close()
	server := &http.Server{Addr: *addr, Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	listener, e := net.Listen("tcp", *addr)
	if e != nil {
		os.Exit(1)
	}
	bounded, e := gateway.LimitListener(listener, 32)
	if e != nil {
		os.Exit(1)
	}
	if *cert != "" || *key != "" || *ca != "" {
		server.TLSConfig, e = remote.TLSConfig(*cert, *key, *ca, "", true)
		if e != nil {
			fmt.Fprintln(os.Stderr, "invalid replica TLS configuration")
			os.Exit(1)
		}
		e = server.ServeTLS(bounded, *cert, *key)
	} else {
		e = server.Serve(bounded)
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, "blob server stopped")
		os.Exit(1)
	}
}
