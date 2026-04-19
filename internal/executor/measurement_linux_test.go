//go:build linux

package executor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCPUMeasurementAvailability(t *testing.T) {
	root := t.TempDir()
	p := slot{group: root}
	if p.measure().CPUStatsAvailable {
		t.Fatal("absent counters claimed available")
	}
	if err := os.WriteFile(filepath.Join(root, "cpu.stat"), []byte("usage_usec 77\nthrottled_usec 88\nnr_throttled 9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m := p.measure()
	if !m.CPUStatsAvailable || m.CPUUsageMicros != 77 || m.CPUThrottledMicros != 88 || m.ThrottledPeriods != 9 {
		t.Fatalf("%+v", m)
	}
	if err := os.WriteFile(filepath.Join(root, "cpu.stat"), []byte("usage_usec bad\nthrottled_usec 88\nnr_throttled 9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if p.measure().CPUStatsAvailable {
		t.Fatal("malformed counters claimed available")
	}
}
