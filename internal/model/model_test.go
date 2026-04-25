package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
)

func fixture(t *testing.T) (*Bundle, []byte, string) {
	t.Helper()
	raw, e := os.ReadFile("../../models/sensor-v1/bundle.json")
	if e != nil {
		t.Fatal(e)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	b, e := Load(raw, digest)
	if e != nil {
		t.Fatal(e)
	}
	return b, raw, digest
}
func input(values []float64) Input {
	in := Input{Version: "sensor-v1"}
	for i, v := range values {
		in.Features = append(in.Features, Feature{Name: Names[i], Value: &v})
	}
	return in
}
func TestGolden(t *testing.T) {
	b, _, _ := fixture(t)
	raw, e := os.ReadFile("../../models/sensor-v1/golden.json")
	if e != nil {
		t.Fatal(e)
	}
	var vectors []struct {
		Features    []float64
		Probability float64
	}
	if e = json.Unmarshal(raw, &vectors); e != nil {
		t.Fatal(e)
	}
	for _, v := range vectors {
		p, e := b.Predict(input(v.Features))
		if e != nil || math.Abs(p-v.Probability) > 1e-12 {
			t.Fatal(p, v, e)
		}
	}
}
func TestRejectInput(t *testing.T) {
	b, _, _ := fixture(t)
	for _, kind := range []string{"missing", "reordered", "units", "version", "nan", "infinity", "range"} {
		t.Run(kind, func(t *testing.T) {
			in := input([]float64{40, 5, 200})
			switch kind {
			case "missing":
				in.Features[0].Value = nil
			case "reordered":
				in.Features[0], in.Features[1] = in.Features[1], in.Features[0]
			case "units":
				in.Features[0].Name = "temperature_f"
			case "version":
				in.Version = "sensor-v2"
			case "nan":
				*in.Features[0].Value = math.NaN()
			case "infinity":
				*in.Features[0].Value = math.Inf(1)
			case "range":
				*in.Features[0].Value = 126
			}
			if _, e := b.Predict(in); e == nil {
				t.Fatal("accepted invalid input")
			}
		})
	}
}
func TestRejectWire(t *testing.T) {
	for _, raw := range []string{`{"version":"sensor-v1","version":"sensor-v1"}`, `{"version":null}`, `{} {}`, `{"unknown":1}`, `{"features":[{"name":"temperature_c","value":1e999}]}`, string(bytes.Repeat([]byte(" "), MaxInputBytes+1))} {
		var in Input
		if StrictJSON([]byte(raw), MaxInputBytes, &in) == nil {
			t.Fatal(raw)
		}
	}
}
func TestRejectBundle(t *testing.T) {
	_, raw, digest := fixture(t)
	if _, e := Load(append(raw, ' '), digest); e == nil {
		t.Fatal("checksum mismatch")
	}
	for _, key := range []string{"schema", "bias", "threshold", "training"} {
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		delete(b, key)
		bad, _ := json.Marshal(b)
		if _, e := Load(bad, fmt.Sprintf("%x", sha256.Sum256(bad))); e == nil {
			t.Fatal("accepted missing", key)
		}
	}
}
