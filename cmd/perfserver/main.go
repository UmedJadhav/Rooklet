// perfserver is an explicitly local lab using the real Linux executor boundary.
// It is not the production gateway and does not replace its authorization/quotas.
package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/gateway"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func main() {
	root := flag.String("root", "", "lab root")
	group := flag.String("cgroup", "", "dedicated cgroup root")
	listen := flag.String("listen", "127.0.0.1:18443", "loopback only")
	flag.Parse()
	if !strings.HasPrefix(*listen, "127.0.0.1:") {
		panic("loopback required")
	}
	token := os.Getenv("ROOKLET_BENCH_TOKEN")
	if len(token) < 32 {
		panic("token required")
	}
	data, err := os.ReadFile(filepath.Join(*root, "performance.wasm"))
	must(err)
	artifact, err := engine.NewArtifact(data, executor.MaxArtifact)
	must(err)
	supervisor, err := executor.New(executor.Config{RootBase: filepath.Join(*root, "executor-roots"), Binary: filepath.Join(*root, "executor"), CgroupRoot: *group, MemoryBytes: 256 << 20, MaxSlots: 2, PerTenant: 1, Timeout: executor.InvocationLimit, PreparationTimeout: executor.PreparationLimit, WarmTimeout: executor.WarmLimit, MaxCompilers: 1})
	must(err)
	defer supervisor.Close()
	var mu sync.Mutex
	var priorPID int
	var coldSequence atomic.Uint64
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "denied", 403)
			return
		}
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(map[string]any{"ready": true, "artifact_sha256": artifact.Digest(), "engine": engine.Version})
			return
		}
		var in struct {
			Workload string `json:"workload"`
			Index    int    `json:"index"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid", 400)
			return
		}
		body := []byte(`{"Name":"rooklet","Values":[1,2,3,4]}`)
		if in.Workload == "inference" {
			body = []byte(`[1,2,3,4,5,6,7,8]`)
		}
		switch in.Workload {
		case "noop", "json", "cpu", "allocation", "output", "cold", "inference", "empty":
		default:
			http.Error(w, "invalid", 400)
			return
		}
		if in.Workload == "empty" {
			json.NewEncoder(w).Encode(map[string]any{"outcome": "success", "baseline": "empty authenticated HTTP without executor"})
			return
		}
		wasm := data
		digest := artifact.Digest()
		if in.Workload == "cold" { // Valid unique custom section changes compilation identity, not behavior.
			suffix := []byte(fmt.Sprintf("run-%020d", coldSequence.Add(1)))
			wasm = append(append([]byte(nil), data...), 0, byte(len(suffix)+1), 0)
			wasm = append(wasm, suffix...)
			a, e := engine.NewArtifact(wasm, executor.MaxArtifact)
			if e != nil {
				http.Error(w, "invalid", 400)
				return
			}
			digest = a.Digest()
		}
		start := time.Now()
		out, m, e := supervisor.Invoke(r.Context(), "bench", executor.Request{Wasm: wasm, ArtifactDigest: digest, Request: abi.Request{Method: "POST", EscapedPath: "/" + in.Workload, Body: body}})
		outcome := "success"
		status := 200
		if e != nil {
			outcome = "unknown"
			status = 503
			if errors.Is(e, executor.ErrBusy) {
				outcome = "rejected"
			}
		} else if out.Error != "" {
			outcome = out.Error
			status = 500
		}
		mu.Lock()
		cold := m.PID != 0 && m.PID != priorPID
		if m.PID != 0 {
			priorPID = m.PID
		}
		mu.Unlock()
		rss := int64(0)
		if b, e := os.ReadFile(fmt.Sprintf("/proc/%d/status", m.PID)); e == nil {
			for _, line := range strings.Split(string(b), "\n") {
				fields := strings.Fields(line)
				if len(fields) > 1 && fields[0] == "VmRSS:" {
					n, _ := strconv.ParseInt(fields[1], 10, 64)
					rss = n * 1024
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"outcome": outcome, "artifact_sha256": digest, "artifact_miss": m.ArtifactMissConfirmed, "compiled_code_miss": out.CompileNanos > 0, "executor_cold_start": cold, "total_internal_ns": time.Since(start).Nanoseconds(), "executor": out, "supervisor": m, "executor_rss_bytes": rss})
	})
	listener, err := net.Listen("tcp", *listen)
	must(err)
	limited, err := gateway.LimitListener(listener, 32)
	must(err)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	server := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx }, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}, ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: executor.InvocationLimit + executor.CleanupLimit + time.Second, IdleTimeout: time.Second, MaxHeaderBytes: 8192}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), executor.InvocationLimit+executor.CleanupLimit+time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	fmt.Println("ready", artifact.Digest())
	err = server.ServeTLS(limited, filepath.Join(*root, "cert.pem"), filepath.Join(*root, "key.pem"))
	if !errors.Is(err, http.ErrServerClosed) {
		must(err)
	}
}
func must(e error) {
	if e != nil {
		panic(e)
	}
}
