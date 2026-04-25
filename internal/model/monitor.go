package model

import (
	"sync"
	"time"
)

const MaxMetricModels = 64
const MaxMetricSamples = 1024
const MinMetricSamples = 32
const MetricRetention = time.Hour

type MetricKey struct{ Tenant, Project, Digest string }
type Summary struct {
	Digest                        string
	Accepted, Rejected, Anomalies uint64
	// Fixed z-score buckets: <-2, [-2,-1), [-1,1), [1,2), >=2.
	// Small windows expose no feature buckets; no raw events are stored.
	FeatureBuckets     *[3][5]uint64 `json:",omitempty"`
	DriftInvestigation bool
	Capped             bool
}
type metricWindow struct {
	until   time.Time
	summary Summary
	buckets [3][5]uint64
}

// Monitor is bounded, volatile telemetry for the control-plane invocation path.
// It is not a billing ledger, a label store or an automatic retraining trigger.
// One-hour windows expire on the next operation; process restart clears them.
type Monitor struct {
	mu      sync.Mutex
	windows map[MetricKey]*metricWindow
}

func (m *Monitor) expire(now time.Time) {
	for key, w := range m.windows {
		if !now.Before(w.until) {
			delete(m.windows, key)
		}
	}
}
func (m *Monitor) Observe(now time.Time, key MetricKey, b *Bundle, in Input, accepted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	if m.windows == nil {
		m.windows = make(map[MetricKey]*metricWindow)
	}
	w := m.windows[key]
	if w == nil {
		if len(m.windows) >= MaxMetricModels {
			return
		}
		w = &metricWindow{until: now.Add(MetricRetention), summary: Summary{Digest: key.Digest}}
		m.windows[key] = w
	}
	if w.summary.Accepted+w.summary.Rejected >= MaxMetricSamples {
		w.summary.Capped = true
		return
	}
	values, e := b.Values(in)
	if !accepted || e != nil {
		w.summary.Rejected++
		return
	}
	probability, e := b.Predict(in)
	if e != nil {
		w.summary.Rejected++
		return
	}
	w.summary.Accepted++
	if probability >= b.Threshold {
		w.summary.Anomalies++
	}
	for i, v := range values {
		z := (v - b.Mean[i]) / b.Scale[i]
		bucket := 0
		for _, edge := range []float64{-2, -1, 1, 2} {
			if z >= edge {
				bucket++
			}
		}
		w.buckets[i][bucket]++
	}
}
func (m *Monitor) Snapshot(now time.Time, tenant, project string) []Summary {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	out := []Summary{}
	for key, w := range m.windows {
		if key.Tenant != tenant || key.Project != project {
			continue
		}
		s := w.summary
		if s.Accepted >= MinMetricSamples {
			bins := w.buckets
			s.FeatureBuckets = &bins
			for _, feature := range bins {
				if float64(feature[0]+feature[4])/float64(s.Accepted) > .3 {
					s.DriftInvestigation = true
				}
			}
		}
		out = append(out, s)
	}
	return out
}
func (m *Monitor) RemoveTenant(tenant string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.windows {
		if key.Tenant == tenant {
			delete(m.windows, key)
		}
	}
}
