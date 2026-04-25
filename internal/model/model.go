// Package model implements the bounded sensor-v1 numeric contract shared by the
// Go guest and monitoring. It performs no training, I/O or dynamic code loading.
package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

const MaxBundleBytes = 3072
const MaxInputBytes = 1024

var ErrContract = errors.New("model_contract_invalid")
var Names = [3]string{"temperature_c", "vibration_mm_s", "pressure_kpa"}
var Limits = [3][2]float64{{-40, 125}, {0, 50}, {0, 500}}

type Bundle struct {
	Schema    int             `json:"schema"`
	Version   string          `json:"version"`
	Features  []string        `json:"features"`
	Bounds    [][2]float64    `json:"bounds"`
	Mean      []float64       `json:"mean"`
	Scale     []float64       `json:"scale"`
	Weights   []float64       `json:"weights"`
	Bias      float64         `json:"bias"`
	Threshold float64         `json:"threshold"`
	Training  json.RawMessage `json:"training"`
}
type Feature struct {
	Name  string   `json:"name"`
	Value *float64 `json:"value"`
}
type Input struct {
	Version  string    `json:"version"`
	Features []Feature `json:"features"`
}
type Output struct {
	Version     string  `json:"version"`
	Digest      string  `json:"digest"`
	Probability float64 `json:"probability"`
	Anomaly     bool    `json:"anomaly"`
}

// StrictJSON rejects duplicate keys, nulls, unknown fields and trailing values.
// A byte limit bounds allocations and nesting before the standard parser runs.
func StrictJSON(raw []byte, limit int, out any) error {
	if len(raw) == 0 || len(raw) > limit {
		return ErrContract
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 12 {
			return ErrContract
		}
		token, e := d.Token()
		if e != nil || token == nil {
			return ErrContract
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, e := d.Token()
				if e != nil {
					return ErrContract
				}
				name, ok := key.(string)
				if !ok || seen[name] {
					return ErrContract
				}
				seen[name] = true
				if e = walk(depth + 1); e != nil {
					return e
				}
			}
		case '[':
			for d.More() {
				if e := walk(depth + 1); e != nil {
					return e
				}
			}
		default:
			return ErrContract
		}
		_, e = d.Token()
		return e
	}
	if walk(0) != nil {
		return ErrContract
	}
	if _, e := d.Token(); e != io.EOF {
		return ErrContract
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrContract
	}
	return nil
}
func Load(raw []byte, checksum string) (*Bundle, error) {
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != checksum {
		return nil, ErrContract
	}
	var b Bundle
	if StrictJSON(raw, MaxBundleBytes, &b) != nil {
		return nil, ErrContract
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil || len(keys) != 10 {
		return nil, ErrContract
	}
	for _, key := range []string{"schema", "version", "features", "bounds", "mean", "scale", "weights", "bias", "threshold", "training"} {
		if _, ok := keys[key]; !ok {
			return nil, ErrContract
		}
	}
	if b.Schema != 1 || b.Version != "sensor-v1" || len(b.Features) != 3 || len(b.Bounds) != 3 || len(b.Mean) != 3 || len(b.Scale) != 3 || len(b.Weights) != 3 || !finite(b.Bias) || math.Abs(b.Bias) > 1e6 || !finite(b.Threshold) || b.Threshold <= 0 || b.Threshold >= 1 {
		return nil, ErrContract
	}
	for i := range Names {
		if b.Features[i] != Names[i] || b.Bounds[i] != Limits[i] || !finite(b.Mean[i]) || b.Mean[i] < Limits[i][0] || b.Mean[i] > Limits[i][1] || !finite(b.Scale[i]) || b.Scale[i] < 1e-9 || b.Scale[i] > 1e9 || !finite(b.Weights[i]) || math.Abs(b.Weights[i]) > 1e6 {
			return nil, ErrContract
		}
	}
	return &b, nil
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func (b *Bundle) Values(input Input) ([3]float64, error) {
	var values [3]float64
	if input.Version != b.Version || len(input.Features) != 3 {
		return values, ErrContract
	}
	for i, f := range input.Features {
		if f.Name != Names[i] || f.Value == nil || !finite(*f.Value) || *f.Value < Limits[i][0] || *f.Value > Limits[i][1] {
			return values, ErrContract
		}
		values[i] = *f.Value
	}
	return values, nil
}
func (b *Bundle) Predict(input Input) (float64, error) {
	values, e := b.Values(input)
	if e != nil {
		return 0, e
	}
	z := b.Bias
	for i, v := range values {
		z += (v - b.Mean[i]) / b.Scale[i] * b.Weights[i]
	}
	if !finite(z) {
		return 0, ErrContract
	}
	if z >= 0 {
		return 1 / (1 + math.Exp(-z)), nil
	}
	ez := math.Exp(z)
	return ez / (1 + ez), nil
}
