//go:build linux

package executor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/sandbox"
)

// Set only in a dedicated diagnostic test binary via -ldflags -X. Production
// builds do not contain this variable, helper or experiment-local protocol.
var coldStageHelper string

func coldStageHelperMain() {
	if os.Geteuid() == 0 || sandbox.Harden() != nil {
		os.Exit(2)
	}
	budget := 5 * time.Second
	if coldStageHelper == "budget25" {
		budget = 25 * time.Second
	}
	if runColdStageHelperBudget(os.Stdin, os.Stdout, budget) != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestLinuxColdPreparationStages(t *testing.T) {
	runColdPreparationExperiment(t, "ROOKLET_TEST_COLD_STAGES", "1", 5*time.Second)
}

// This explicit sizing mode is not production acceptance. It changes only the
// test helper compiler/parent preparation ceilings, never CPU/memory/guest limits.
func TestLinuxColdPreparationSizing(t *testing.T) {
	runColdPreparationExperiment(t, "ROOKLET_TEST_COLD_SIZING", "budget25", 25*time.Second)
}

func runColdPreparationExperiment(t *testing.T, optIn, selector string, budget time.Duration) {
	t.Helper()
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	fixture := os.Getenv("ROOKLET_TEST_WASM")
	if os.Getenv(optIn) != "1" || root == "" || fixture == "" {
		t.Skip("opt-in cold preparation stages require exact artifact and owned Linux scope")
	}
	if coldStageHelper != selector {
		t.Fatal("diagnostic test binary was not built with the helper selector")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if expected := os.Getenv("ROOKLET_TEST_WASM_SHA256"); !ValidArtifactDigest(expected) || expected != digest {
		t.Fatal("exact artifact digest absent or mismatched")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("test_helper_sha256=%x artifact_sha256=%s artifact_bytes=%d preparation_ceiling_ns=%d compiler_ceiling_ns=%d cpu_max=50000/100000 memory_bytes=%d production_acceptance=false sizing=%t", sha256.Sum256(helper), digest, len(data), budget, budget, 256<<20, selector == "budget25")
	s, err := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: 256 << 20, MaxSlots: 1, PerTenant: 1, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error("owned supervisor cleanup failed", err)
		}
	}()
	// Like Invoke, start before acquiring the fresh slot. The explicit sizing
	// experiment overrides only this test deadline; Supervisor.Invoke is unchanged.
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	start := time.Now()
	p, err := s.acquire(ctx, "cold-stages")
	if err != nil {
		t.Fatal("acquire", FailureClass(err))
	}
	before := p.measure()
	type observation struct {
		Stage       coldStage
		ParentNanos int64
	}
	observations := make([]observation, 0, 5)
	done := make(chan error, 1)
	go func() {
		in := Request{Prefetch: true, ArtifactDigest: digest}
		if err := WriteFrame(p.in, in); err != nil {
			done <- err
			return
		}
		for _, expected := range []string{"reference_miss", "decoded", "verified", "compile_started", "compile_finished"} {
			stage, err := readColdStage(p.out, expected)
			if err != nil {
				done <- err
				return
			}
			observations = append(observations, observation{stage, int64(time.Since(start))})
			if expected == "reference_miss" {
				in.Wasm = data
				if err := WriteFrame(p.in, in); err != nil {
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
		_ = os.WriteFile(filepath.Join(p.group, "cgroup.kill"), []byte("1"), 0600)
		_ = p.cmd.Process.Kill()
		p.in.Close()
		p.out.Close()
		<-done
	}
	after := p.measure()
	for _, observation := range observations {
		t.Logf("milestone=%s stage_ns=%d parent_ns=%d", observation.Stage.Stage, observation.Stage.Nanos, observation.ParentNanos)
	}
	t.Logf("wall_ns=%d class=%s cpu_available=%t cpu_usage_us=%d cpu_throttled_us=%d throttled_periods=%d oom=%d memory_current=%d memory_current_available=%t memory_peak=%d memory_peak_available=%t", time.Since(start).Nanoseconds(), FailureClass(err), before.CPUStatsAvailable && after.CPUStatsAvailable, after.CPUUsageMicros-before.CPUUsageMicros, after.CPUThrottledMicros-before.CPUThrottledMicros, after.ThrottledPeriods-before.ThrottledPeriods, after.OOMKills, after.MemoryCurrent, coldProbeCounterAvailable(filepath.Join(p.group, "memory.current")), after.MemoryPeak, coldProbeCounterAvailable(filepath.Join(p.group, "memory.peak")))
	if err != nil {
		t.Fatal("cold preparation probe incomplete; last milestone bounds the unresolved stage")
	}
}

func coldProbeCounterAvailable(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return err == nil && n >= 0
}
