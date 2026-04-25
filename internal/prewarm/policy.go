// Package prewarm evaluates advisory retention decisions. It has no executor,
// scheduler, network, or cache capability; all production proposals are shadow.
package prewarm

import (
	"encoding/json"
	"errors"
	"math"
	"time"
)

const Version = "prewarm-v1"

var Names = [6]string{"interarrival_s", "rate_10s", "artifact_bytes", "compile_ms", "memory_pressure", "cold_ms"}

type Model struct {
	Version   string     `json:"version"`
	Names     [6]string  `json:"names"`
	Mean      [6]float64 `json:"mean"`
	Scale     [6]float64 `json:"scale"`
	Weights   [6]float64 `json:"weights"`
	Bias      float64    `json:"bias"`
	Threshold float64    `json:"threshold"`
}

func Load(data []byte) (Model, error) {
	var m Model
	var dimensions map[string]json.RawMessage
	if len(data) > 4096 || json.Unmarshal(data, &dimensions) != nil {
		return m, errors.New("invalid prewarm model")
	}
	for _, name := range []string{"names", "mean", "scale", "weights"} {
		var elements []json.RawMessage
		if json.Unmarshal(dimensions[name], &elements) != nil || len(elements) != 6 {
			return m, errors.New("invalid prewarm model dimensions")
		}
	}
	if len(data) > 4096 || json.Unmarshal(data, &m) != nil || !m.valid() {
		return Model{}, errors.New("invalid prewarm model")
	}
	return m, nil
}
func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }
func (m Model) valid() bool {
	if m.Version != Version || m.Names != Names || !finite(m.Bias) || m.Threshold != .5 {
		return false
	}
	for i := range m.Mean {
		if !finite(m.Mean[i]) || !finite(m.Scale[i]) || m.Scale[i] <= 0 || !finite(m.Weights[i]) {
			return false
		}
	}
	return true
}
func (m Model) Probability(x [6]float64) float64 {
	z := m.Bias
	for i := range x {
		z += m.Weights[i] * (x[i] - m.Mean[i]) / m.Scale[i]
	}
	z = math.Max(-40, math.Min(40, z))
	return 1 / (1 + math.Exp(-z))
}

type Features struct {
	Values      [6]float64 `json:"values"`
	AvailableAt time.Time  `json:"available_at"`
	Missing     bool       `json:"missing"`
}

// Constraints are outside the learned model. Unknown eligibility fails closed.
// In live shadow mode the service cannot attest scheduler capacity, so Eligible
// is false. Any future actuator must revalidate tenant/runtime/fenced capacity.
type Constraints struct {
	Eligible      bool
	ArtifactBytes int64
	FreeSlots     int
	FreeBytes     int64
}
type Decision struct {
	Version         string  `json:"version"`
	Mode            string  `json:"mode"`
	Baseline        string  `json:"baseline"`
	Proposed        bool    `json:"proposed"`
	Allowed         bool    `json:"allowed"`
	Applied         bool    `json:"applied"`
	Reason          string  `json:"reason"`
	Probability     float64 `json:"probability"`
	PredictionNanos int64   `json:"prediction_ns"`
}

func Decide(now time.Time, f Features, m Model, c Constraints, budget time.Duration) Decision {
	start := time.Now()
	d := Decision{Version: m.Version, Mode: "shadow", Baseline: "no-prewarm", Reason: "ok"}
	// No spawned work: prediction always has six multiply-adds.
	if !m.valid() {
		d.Reason = "model-error"
	} else if budget <= 0 {
		d.Reason = "budget"
	} else if f.Missing {
		d.Reason = "missing"
	} else if f.AvailableAt.After(now) || now.Sub(f.AvailableAt) > 30*time.Second {
		d.Reason = "stale"
	} else {
		for i, x := range f.Values {
			if !finite(x) || x < 0 || (i == 4 && x > 1) {
				d.Reason = "invalid"
				break
			}
			if math.Abs((x-m.Mean[i])/m.Scale[i]) > 8 {
				d.Reason = "drift"
				break
			}
		}
		if d.Reason == "ok" {
			d.Probability = m.Probability(f.Values)
			if !finite(d.Probability) {
				d.Reason = "model-error"
			} else {
				d.Proposed = d.Probability >= m.Threshold
			}
		}
	}
	d.PredictionNanos = time.Since(start).Nanoseconds()
	if d.PredictionNanos > budget.Nanoseconds() {
		d.Reason = "budget"
		d.Proposed = false
	}
	d.Allowed = d.Reason == "ok" && d.Proposed && c.Eligible && c.ArtifactBytes > 0 && c.ArtifactBytes <= 10<<20 && c.FreeSlots > 0 && c.FreeBytes >= 128<<20
	// Applied deliberately stays false, even when constraints permit a proposal.
	return d
}
