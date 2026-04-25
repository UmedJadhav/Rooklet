package model

import (
	"fmt"
	"testing"
	"time"
)

func TestMonitorPrivacyBoundsAndDrift(t *testing.T) {
	b, _, digest := fixture(t)
	var monitor Monitor
	now := time.Now()
	key := MetricKey{"a", "p", digest}
	in := input([]float64{100, 5, 200})
	for i := 0; i < 31; i++ {
		monitor.Observe(now, key, b, in, true)
	}
	if monitor.Snapshot(now, "a", "p")[0].FeatureBuckets != nil {
		t.Fatal("small cohort exposed")
	}
	monitor.Observe(now, key, b, in, true)
	s := monitor.Snapshot(now, "a", "p")[0]
	if !s.DriftInvestigation || s.FeatureBuckets == nil {
		t.Fatal(s)
	}
	if len(monitor.Snapshot(now, "other", "p")) != 0 {
		t.Fatal("tenant leak")
	}
	for i := 0; i < 2000; i++ {
		monitor.Observe(now, key, b, in, true)
	}
	s = monitor.Snapshot(now, "a", "p")[0]
	if s.Accepted != MaxMetricSamples || !s.Capped {
		t.Fatal(s)
	}
	for i := 0; i < 100; i++ {
		monitor.Observe(now, MetricKey{"a", "p", fmt.Sprint(i)}, b, in, true)
	}
	if len(monitor.windows) != MaxMetricModels {
		t.Fatal(len(monitor.windows))
	}
	if len(monitor.Snapshot(now.Add(MetricRetention), "a", "p")) != 0 {
		t.Fatal("retention")
	}
	monitor.Observe(now, key, b, in, false)
	monitor.RemoveTenant("a")
	if len(monitor.windows) != 0 {
		t.Fatal("deletion")
	}
}
