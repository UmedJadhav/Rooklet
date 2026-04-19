//go:build linux

package executor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
)

// TestLinuxColdPrefetchProbe is an opt-in diagnostic, not a substitute for cold
// invocation acceptance. Use the exact demo artifact in a new owned scope. The
// first request cannot instantiate or execute a guest. On any ambiguous outcome
// the experiment stops; it never replays that request or silently warms a demo.
func TestLinuxColdPrefetchProbe(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	binary := os.Getenv("ROOKLET_TEST_EXECUTOR")
	fixture := os.Getenv("ROOKLET_TEST_WASM")
	expected := os.Getenv("ROOKLET_TEST_WASM_SHA256")
	if os.Getenv("ROOKLET_TEST_COLD_PREFETCH") != "1" || root == "" || binary == "" || fixture == "" {
		t.Skip("opt-in cold prefetch probe requires owned Linux scope, actual executor and exact hostile.wasm")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if !ValidArtifactDigest(expected) || digest != expected {
		t.Fatal("exact artifact SHA256 prerequisite absent or mismatched")
	}
	helper, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("executor_sha256=%x", sha256.Sum256(helper))
	s, err := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: 256 << 20, MaxSlots: 1, PerTenant: 1, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error("owned supervisor cleanup failed", err)
		}
	}()
	t.Logf("probe=compile_only artifact_sha256=%s artifact_bytes=%d supervisor_ns=%d memory_bytes=%d cpu_max=50000/100000", digest, len(data), 5*time.Second, 256<<20)
	start := time.Now()
	out, measurement, err := s.Invoke(context.Background(), "cold-probe", Request{Prefetch: true, Wasm: data, ArtifactDigest: digest})
	t.Logf("probe=compile_only wall_ns=%d class=%s worker_error=%s measurement=%+v", time.Since(start).Nanoseconds(), FailureClass(err), out.Error, measurement)
	if err != nil || out.Error != "" {
		t.Fatal("prefetch did not complete; guest execution excluded, decode/verification/compilation remain unresolved")
	}
	if !measurement.WorkerTimingsAvailable || measurement.Exchanges != 2 || !measurement.ArtifactMissConfirmed || out.CacheHit || out.CompileNanos <= 0 || out.InstantiateNanos != 0 || out.GuestExecuteNanos != 0 || out.ExecuteNanos != 0 || out.Response.Status != 0 {
		t.Fatal("unexpected cold compile-only outcome")
	}
	// A distinct benign invocation follows only a confirmed completed prefetch.
	// No customer request is replayed. This fixture returns a fresh sentinel 1.
	start = time.Now()
	out, measurement, err = s.Invoke(context.Background(), "cold-probe", Request{ArtifactDigest: digest, Request: abi.Request{Method: "GET", EscapedPath: "/"}})
	t.Logf("probe=warm_fresh_guest wall_ns=%d class=%s worker_error=%s measurement=%+v", time.Since(start).Nanoseconds(), FailureClass(err), out.Error, measurement)
	if err != nil || out.Error != "" || !out.CacheHit || measurement.Exchanges != 2 || out.CompileNanos != 0 || out.Response.Status != 200 || string(out.Response.Body) != "1" {
		t.Fatal("warm fresh guest probe failed")
	}
}
