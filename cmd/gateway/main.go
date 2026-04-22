// gateway serves one local immutable function artifact for the development tenant.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"rooklet.local/rooklet/internal/clusterapp"
	"rooklet.local/rooklet/internal/command"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/gateway"
)

func main() { os.Exit(run()) }
func run() int {
	if len(os.Args) == 3 && os.Args[1] == "-cluster-config" {
		if err := clusterapp.Run("gateway", os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	if len(os.Args) == 2 && os.Args[1] == "doctor" {
		return command.Run("gateway", os.Args[1:], os.Stdout, os.Stderr)
	}
	flags := flag.NewFlagSet("gateway", flag.ContinueOnError)
	wasm := flags.String("wasm", "artifacts/function.wasm", "local immutable function-v1 artifact")
	addr := flags.String("listen", "127.0.0.1:8080", "development HTTP/1 listen address")
	workers := flags.Int("workers", 4, "fixed worker actors")
	queue := flags.Int("queue", 16, "queued invocations")
	connections := flags.Int("connections", 64, "accepted TCP connection ceiling")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return 2
	}
	f, err := os.Open(*wasm)
	if err != nil {
		fmt.Fprintln(os.Stderr, "artifact_invalid")
		return 1
	}
	data, err := io.ReadAll(io.LimitReader(f, (10<<20)+1))
	f.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "artifact_invalid")
		return 1
	}
	config := engine.DefaultConfig()
	artifact, err := engine.NewArtifact(data, config.MaxArtifactBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	config.MaxConcurrent = *workers
	e, err := engine.New(config)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// Validate/prefetch the immutable local artifact before opening admission.
	compileCtx, compileCancel := context.WithTimeout(context.Background(), config.CompileTimeout)
	program, _, err := e.Compile(compileCtx, artifact, engine.FunctionV1)
	compileCancel()
	if err != nil {
		e.Close(context.Background())
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := program.Close(); err != nil {
		e.Close(context.Background())
		return 1
	}
	c := gateway.DefaultConfig()
	c.Workers = *workers
	c.Queue = *queue
	c.TenantConcurrency = *workers + *queue
	service, err := gateway.New(c, &gateway.LocalRunner{Engine: e, Artifact: artifact})
	if err != nil {
		e.Close(context.Background())
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		service.Close(context.Background())
		fmt.Fprintln(os.Stderr, "listen failed")
		return 1
	}
	bounded, err := gateway.LimitListener(listener, *connections)
	if err != nil {
		listener.Close()
		service.Close(context.Background())
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	server := service.HTTPServer()
	served := make(chan error, 1)
	go func() { served <- server.Serve(bounded) }()
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		encoder := json.NewEncoder(os.Stdout)
		for event := range service.Events() {
			if encoder.Encode(event) != nil {
				return
			}
		}
	}()
	fmt.Fprintf(os.Stderr, "development gateway http://%s/invoke artifact=%s %s\n", listener.Addr(), artifact.Digest(), service)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	status := 0
	select {
	case <-ctx.Done():
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			status = 1
		}
	}
	service.StopAdmission()
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := server.Shutdown(drain); err != nil {
		server.Close()
	}
	if err := service.Close(drain); err != nil {
		// Close already cancelled remaining work. Reserve a distinct bounded cleanup
		// interval; never report a successful graceful drain after a deadline.
		status = 1
		cleanup, finish := context.WithTimeout(context.Background(), time.Second)
		if err := service.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup incomplete")
		}
		finish()
	}
	cancel()
	select {
	case <-logged:
	case <-time.After(time.Second):
		fmt.Fprintln(os.Stderr, "telemetry flush deadline exceeded")
		status = 1
	}
	json.NewEncoder(os.Stderr).Encode(service.Snapshot())
	return status
}
