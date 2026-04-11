// A source-built HTTP/Wasm demo and finite, same-host overload experiment.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"sync"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/gateway"
)

type delayed struct {
	*gateway.LocalRunner
	delay time.Duration
}

func (d *delayed) Invoke(ctx context.Context, r abi.Request) (engine.FunctionResult, error) {
	if d.delay > 0 {
		timer := time.NewTimer(d.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return engine.FunctionResult{}, ctx.Err()
		}
	}
	return d.LocalRunner.Invoke(ctx, r)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	trials := flag.Int("trials", 0, "overload trials; zero runs the short demo")
	commit := flag.String("commit", "working-tree", "source revision")
	flag.Parse()
	b, err := os.ReadFile("artifacts/function.wasm")
	if err != nil {
		return err
	}
	ec := engine.DefaultConfig()
	e, err := engine.New(ec)
	if err != nil {
		return err
	}
	a, err := engine.NewArtifact(b, ec.MaxArtifactBytes)
	if err != nil {
		return err
	}
	// Explicit prefetch: this experiment measures warm capacity, not cold latency.
	warmCtx, warmCancel := context.WithTimeout(context.Background(), ec.CompileTimeout)
	program, warmTiming, err := e.Compile(warmCtx, a, engine.FunctionV1)
	warmCancel()
	if err != nil {
		return err
	}
	if err := program.Close(); err != nil {
		return err
	}
	runner := &delayed{LocalRunner: &gateway.LocalRunner{Engine: e, Artifact: a}}
	if *trials > 0 {
		runner.delay = 50 * time.Millisecond
	}
	cfg := gateway.DefaultConfig()
	cfg.Workers = 2
	cfg.Queue = 4
	cfg.TenantConcurrency = 6
	cfg.TelemetryCapacity = 512
	s, err := gateway.New(cfg, runner)
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	l, err := gateway.LimitListener(raw, 32)
	if err != nil {
		return err
	}
	server := s.HTTPServer()
	go server.Serve(l)
	defer server.Close()
	transport := &http.Transport{MaxConnsPerHost: 32, MaxIdleConnsPerHost: 32}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	url := "http://" + raw.Addr().String() + "/invoke"
	encoder := json.NewEncoder(os.Stdout)
	var output sync.Mutex
	emit := func(v any) {
		output.Lock()
		defer output.Unlock()
		if err := encoder.Encode(v); err != nil {
			panic(err)
		}
	}
	prediction := "two binary round trips preserve bytes and fresh guest state"
	offeredRate := 0
	if *trials > 0 {
		prediction = "with 2 workers and 50ms added service time capacity <=40/s; queue plateaus at 4; overload rejected promptly"
		offeredRate = 200
	}
	emit(map[string]any{"kind": "manifest", "commit": *commit, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.NumCPU(), "engine": engine.Version, "artifact": a.Digest(), "config": cfg, "delay_ns": runner.delay, "offered_per_second": offeredRate, "prefetch": warmTiming, "trial_seconds": 1, "generator_concurrency": 32, "placement": "same host loopback; not a production network benchmark", "prediction": prediction})
	for i := 0; i < 2; i++ {
		r, err := client.Post(url, "application/octet-stream", bytes.NewReader([]byte{0, 255, 128}))
		if err != nil {
			return err
		}
		body, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return err
		}
		if r.StatusCode != 201 || !bytes.Equal(body, []byte{0, 255, 128}) || r.Header.Get("X-Calls") != "1" {
			return fmt.Errorf("round trip failed: %d", r.StatusCode)
		}
		emit(map[string]any{"kind": "demo", "status": r.StatusCode, "body": fmt.Sprintf("%x", body), "fresh_calls": r.Header.Get("X-Calls"), "cookies": r.Header.Values("Set-Cookie")})
	}
	telemetryDone := make(chan struct{})
	go func() {
		defer close(telemetryDone)
		for range s.Events() {
		}
	}()
	for trial := 0; trial < *trials; trial++ {
		before := s.Snapshot()
		baseline := runtime.NumGoroutine()
		stopSample := make(chan struct{})
		sampleDone := make(chan struct{})
		maxQueue, maxActive, maxGoroutines := 0, 0, baseline
		go func() {
			defer close(sampleDone)
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopSample:
					return
				case <-ticker.C:
					st := s.Snapshot()
					maxQueue = max(maxQueue, st.QueueDepth)
					maxActive = max(maxActive, st.Active)
					maxGoroutines = max(maxGoroutines, runtime.NumGoroutine())
				}
			}
		}()
		start := time.Now()
		var wg sync.WaitGroup
		slots := make(chan struct{}, 32)
		var mu sync.Mutex
		latencies := make([]time.Duration, 0, 200)
		successLatencies := make([]time.Duration, 0, 200)
		maxDrift := time.Duration(0)
		skipped := 0
		success, rejected, other := 0, 0, 0
		for i := 0; i < 200; i++ {
			scheduled := start.Add(time.Duration(i) * 5 * time.Millisecond)
			if delay := time.Until(scheduled); delay > 0 {
				time.Sleep(delay)
			}
			select {
			case slots <- struct{}{}:
			default:
				skipped++
				continue
			}
			wg.Add(1)
			go func(sequence int, scheduled time.Time) {
				defer wg.Done()
				defer func() { <-slots }()
				actual := time.Now()
				r, err := client.Post(url, "application/octet-stream", bytes.NewBufferString("load"))
				status := 0
				if err == nil {
					status = r.StatusCode
					_, err = io.Copy(io.Discard, r.Body)
					r.Body.Close()
				}
				latency := time.Since(actual)
				mu.Lock()
				latencies = append(latencies, latency)
				maxDrift = max(maxDrift, actual.Sub(scheduled))
				if status == 201 && err == nil {
					success++
					successLatencies = append(successLatencies, latency)
				} else if status == 503 {
					rejected++
				} else {
					other++
				}
				mu.Unlock()
				emit(map[string]any{"kind": "sample", "trial": trial, "sequence": sequence, "scheduled_ns": scheduled.Sub(start), "actual_ns": actual.Sub(start), "latency_ns": latency, "status": status, "transport_error": err != nil})
			}(i, scheduled)
		}
		wg.Wait()
		retireDeadline := time.Now().Add(time.Second)
		for s.Snapshot().Active != 0 {
			if time.Now().After(retireDeadline) {
				return fmt.Errorf("trial did not retire")
			}
			time.Sleep(time.Millisecond)
		}
		elapsed := time.Since(start)
		close(stopSample)
		<-sampleDone
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		p := func(q float64) time.Duration {
			if len(latencies) == 0 {
				return 0
			}
			return latencies[int(q*float64(len(latencies)-1))]
		}
		after := s.Snapshot()
		sort.Slice(successLatencies, func(i, j int) bool { return successLatencies[i] < successLatencies[j] })
		successP := func(q float64) time.Duration {
			if len(successLatencies) == 0 {
				return 0
			}
			return successLatencies[int(q*float64(len(successLatencies)-1))]
		}
		if maxQueue > cfg.Queue || maxActive > cfg.TenantConcurrency || success+rejected+other+skipped != 200 || other != 0 || after.Admitted-before.Admitted != uint64(success) || after.Rejected-before.Rejected != uint64(rejected) {
			return fmt.Errorf("trial conservation/capacity failure: success=%d rejected=%d other=%d skipped=%d", success, rejected, other, skipped)
		}
		emit(map[string]any{"kind": "trial", "trial": trial, "elapsed_ns": elapsed, "offered": 200, "generator_skipped": skipped, "success": success, "rejected": rejected, "other": other, "success_p50_ns": successP(.5), "success_p95_ns": successP(.95), "success_p99_ns": successP(.99), "max_generator_drift_ns": maxDrift, "p50_ns": p(.5), "p95_ns": p(.95), "p99_ns": p(.99), "max_queue": maxQueue, "max_active": maxActive, "goroutines_baseline": baseline, "goroutines_peak": maxGoroutines, "admitted_delta": after.Admitted - before.Admitted, "rejected_delta": after.Rejected - before.Rejected, "snapshot": after})
	}
	s.StopAdmission()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		return err
	}
	if err := s.Close(ctx); err != nil {
		return err
	}
	<-telemetryDone
	final := s.Snapshot()
	if final.Active != 0 || final.Running != 0 || final.QueueDepth != 0 || final.Actors.Actors != 0 || final.Actors.Waiters != 0 || final.Engine.ActivePrograms != 0 || final.Engine.ArtifactBytes != 0 {
		return fmt.Errorf("resources did not retire")
	}
	emit(map[string]any{"kind": "retired", "snapshot": s.Snapshot()})
	return nil
}
