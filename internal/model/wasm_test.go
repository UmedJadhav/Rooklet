package model_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/model"
	"testing"
	"time"
)

func TestWasmParity(t *testing.T) {
	raw, e := os.ReadFile("../../models/sensor-v1/bundle.json")
	if e != nil {
		t.Fatal(e)
	}
	checksum := fmt.Sprintf("%x", sha256.Sum256(raw))
	env := map[string]string{"APP_MODEL_BUNDLE": string(raw), "APP_MODEL_DIGEST": checksum}
	ctx := context.Background()
	config := engine.DefaultConfig()
	config.CompileTimeout = time.Minute
	config.InvokeTimeout = 5 * time.Second
	host, e := engine.New(config)
	if e != nil {
		t.Fatal(e)
	}
	defer host.Close(ctx)
	artifact, e := engine.ReadArtifact(ctx, "../../artifacts/model.wasm", config.MaxArtifactBytes)
	if e != nil {
		t.Fatal("run make fixture first:", e)
	}
	program, _, e := host.Compile(ctx, artifact, engine.FunctionV1)
	if e != nil {
		t.Fatal(e)
	}
	defer program.Close()
	golden, e := os.ReadFile("../../models/sensor-v1/golden.json")
	if e != nil {
		t.Fatal(e)
	}
	var vectors []struct {
		Features    []float64
		Probability float64
	}
	if e = json.Unmarshal(golden, &vectors); e != nil {
		t.Fatal(e)
	}
	maximum := 0.
	for _, v := range vectors {
		in := model.Input{Version: "sensor-v1"}
		for i, value := range v.Features {
			in.Features = append(in.Features, model.Feature{Name: model.Names[i], Value: &value})
		}
		body, _ := json.Marshal(in)
		out, e := program.InvokeEnvironment(ctx, abi.Request{Method: "POST", EscapedPath: "/", Body: body}, env)
		if e != nil {
			t.Fatal(e)
		}
		var result model.Output
		if e = json.Unmarshal(out.Response.Body, &result); e != nil {
			t.Fatal(e)
		}
		delta := math.Abs(result.Probability - v.Probability)
		maximum = math.Max(maximum, delta)
		if out.Response.Status != 200 || result.Digest != checksum || delta > 1e-12 {
			t.Fatal(out, result, v, delta)
		}
	}
	for _, body := range []string{`{"version":"sensor-v1","features":[]}`, `{"version":"sensor-v1","features":[{"name":"pressure_kpa","value":200},{"name":"vibration_mm_s","value":5},{"name":"temperature_c","value":40}]}`, `{"version":"sensor-v1","features":[{"name":"temperature_c","value":null}]}`, `{"version":"sensor-v1","features":[{"name":"temperature_c","value":1e999}]}`} {
		out, e := program.InvokeEnvironment(ctx, abi.Request{Method: "POST", EscapedPath: "/", Body: []byte(body)}, env)
		if e != nil || out.Response.Status != 400 {
			t.Fatal(out, e)
		}
	}
	env["APP_MODEL_DIGEST"] = "wrong"
	if _, e = program.InvokeEnvironment(ctx, abi.Request{Method: "POST", EscapedPath: "/"}, env); e == nil {
		t.Fatal("guest accepted mismatched bundle")
	}
	t.Logf("Python/WASI vectors=%d max_absolute_error=%.17g tolerance=1e-12", len(vectors), maximum)
}
