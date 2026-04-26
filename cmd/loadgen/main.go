// loadgen is a bounded offline experiment client, never a production traffic service.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"rooklet.local/rooklet/internal/load"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

func cpu() float64 {
	var r syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &r)
	return float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
}
func main() {
	url := flag.String("url", "", "HTTPS experiment endpoint")
	ca := flag.String("ca", "", "CA PEM")
	output := flag.String("out", "", "raw JSON output")
	work := flag.String("workload", "noop", "workload")
	rate := flag.Float64("rate", 1, "arrivals/second")
	count := flag.Int("count", 20, "scheduled arrivals")
	concurrency := flag.Int("concurrency", 8, "generator worker cap")
	bandwidth := flag.Float64("link-bytes-per-second", 125000000, "assumed link ceiling, not measured capacity")
	flag.Parse()
	if !strings.HasPrefix(*url, "https://") || *output == "" {
		panic("HTTPS URL and output required")
	}
	pem, err := os.ReadFile(*ca)
	must(err)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		panic("CA invalid")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}, MaxConnsPerHost: *concurrency, MaxIdleConnsPerHost: *concurrency}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	token := os.Getenv("ROOKLET_BENCH_TOKEN")
	if len(token) < 32 {
		panic("benchmark token required")
	}
	start := time.Now()
	startCPU := cpu()
	samples, err := load.Run(context.Background(), load.Config{Rate: *rate, Count: *count, Concurrency: *concurrency, Timeout: 6 * time.Second, MaxLateness: time.Duration(max(float64(time.Millisecond), float64(time.Second) / *rate))}, func(ctx context.Context, i int) load.Result {
		body, _ := json.Marshal(map[string]any{"workload": *work, "index": i})
		request, e := http.NewRequestWithContext(ctx, "POST", *url, bytes.NewReader(body))
		if e != nil {
			return load.Result{Outcome: "generator_error"}
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, e := client.Do(request)
		if e != nil {
			outcome := "transport_unknown"
			if ctx.Err() != nil {
				outcome = "timeout_unknown"
			}
			return load.Result{Outcome: outcome}
		}
		defer response.Body.Close()
		b, e := io.ReadAll(io.LimitReader(response.Body, 2<<20+1))
		if e != nil || len(b) > 2<<20 {
			return load.Result{Outcome: "response_error", Status: response.StatusCode}
		}
		var detail any
		if json.Unmarshal(b, &detail) != nil {
			detail = string(b)
		}
		// Preserve wire-byte counts but retain only a digest of the synthetic body.
		if d, ok := detail.(map[string]any); ok {
			if ex, ok := d["executor"].(map[string]any); ok {
				if response, ok := ex["Response"].(map[string]any); ok {
					if body, ok := response["body"].(string); ok {
						response["body_base64_sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
						response["body_base64_length"] = len(body)
						delete(response, "body")
					}
					if body, ok := response["Body"].(string); ok {
						response["body_base64_sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
						response["body_base64_length"] = len(body)
						delete(response, "Body")
					}
				}
			}
		}
		outcome := "success"
		if response.StatusCode == 429 || response.StatusCode == 503 {
			outcome = "rejected"
		} else if response.StatusCode != 200 {
			outcome = "error"
		}
		if m, ok := detail.(map[string]any); ok {
			if v, ok := m["outcome"].(string); ok {
				outcome = v
			}
		}
		return load.Result{Outcome: outcome, Status: response.StatusCode, Bytes: int64(len(b)), Detail: detail}
	})
	must(err)
	elapsed := time.Since(start).Seconds()
	cpuSeconds := cpu() - startCPU
	counts := map[string]int{}
	var latencies, scheduled, lag []int64
	var bytesRead int64
	for _, s := range samples {
		counts[s.Outcome]++
		bytesRead += s.Bytes
		if s.Actual != 0 {
			latencies = append(latencies, s.Latency)
			scheduled = append(scheduled, s.ScheduledLatency)
			lag = append(lag, s.Lag)
		}
	}
	quantiles := func(v []int64) map[string]int64 {
		sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
		out := map[string]int64{}
		if len(v) > 0 {
			for name, p := range map[string]float64{"p50": .5, "p95": .95, "p99": .99} {
				out[name] = v[min(len(v)-1, int(float64(len(v)-1)*p))]
			}
		}
		return out
	}
	report := map[string]any{"workload": *work, "offered_rate": *rate, "offered": *count, "sent": len(latencies), "outcomes": counts, "elapsed_seconds": elapsed, "successful_throughput": float64(counts["success"]) / elapsed, "latency_ns": quantiles(latencies), "scheduled_latency_ns": quantiles(scheduled), "send_lag_ns": quantiles(lag), "generator_cpu_seconds": cpuSeconds, "generator_cpu_core_utilization": cpuSeconds / elapsed, "generator_cpus": runtime.NumCPU(), "response_bytes": bytesRead, "response_bytes_per_second": float64(bytesRead) / elapsed, "assumed_link_bytes_per_second": *bandwidth, "link_fraction_lower_bound": float64(bytesRead) / elapsed / *bandwidth, "generator_cpu_saturation": cpuSeconds/elapsed > float64(runtime.GOMAXPROCS(0))*.8, "network_saturation_suspected": float64(bytesRead)/elapsed / *bandwidth > .8, "network_note": "HTTP response payload lower bound excludes TLS, SSH and request bytes; assumed ceiling is not a physical link measurement", "samples": samples}
	data, err := json.MarshalIndent(report, "", "  ")
	must(err)
	must(os.WriteFile(*output, append(data, '\n'), 0644))
	fmt.Printf("%s offered=%d sent=%d outcomes=%v elapsed=%.3fs\n", *work, *count, len(latencies), counts, elapsed)
}
func must(e error) {
	if e != nil {
		panic(e)
	}
}
