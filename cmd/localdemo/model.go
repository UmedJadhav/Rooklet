//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/model"
	"time"
)

func modelDemo(api *demoAPI, packageDir, management string) {
	raw, e := os.ReadFile(filepath.Join(packageDir, "artifacts", "bundle.json"))
	must(e)
	code, e := os.ReadFile(filepath.Join(packageDir, "artifacts", "model.wasm"))
	must(e)
	for trial := 0; trial < 5; trial++ {
		start := time.Now()
		api.call("GET", "/v1/model-metrics", management, nil, 200)
		sample, _ := json.Marshal(map[string]any{"kind": "phase09_sample", "workload": "empty-control-baseline", "trial": trial, "client_ns": time.Since(start).Nanoseconds(), "status": 200})
		fmt.Println(string(sample))
	}
	checksum := fmt.Sprintf("%x", sha256.Sum256(raw))
	bundle, e := model.Load(raw, checksum)
	must(e)
	upload := func(id, kind string, data []byte) {
		api.call("POST", "/v1/artifacts", management, map[string]any{"ID": id, "Kind": kind, "Digest": fmt.Sprintf("%x", sha256.Sum256(data)), "Size": len(data)}, 200)
		api.call("PUT", "/v1/artifacts/"+id+"/bytes", management, data, 200)
		api.call("POST", "/v1/artifacts/"+id+"/finalize", management, nil, 200)
	}
	upload("sensor-model", "model", raw)
	api.call("POST", "/v1/endpoints", management, map[string]string{"ID": "sensor"}, 200)
	api.call("POST", "/v1/versions", management, map[string]string{"ID": "sensor-config", "Kind": "config", "Value": "{}"}, 200)
	token := api.token(management, "invocation", "sensor")
	in := model.Input{Version: "sensor-v1"}
	for i, v := range []float64{55, 7, 200} {
		in.Features = append(in.Features, model.Feature{Name: model.Names[i], Value: &v})
	}
	body, e := json.Marshal(in)
	must(e)
	expected, e := bundle.Predict(in)
	must(e)
	invoke := func(label string, trial int, payload []byte, status int, digest string) model.Output {
		fmt.Printf("PHASE09_ATTEMPT workload=%s trial=%d\n", label, trial)
		start := time.Now()
		data := api.call("POST", "/v1/invoke/sensor", token, abi.Request{Method: "POST", EscapedPath: "/", Body: payload}, 200)
		elapsed := time.Since(start)
		var response abi.Response
		must(json.Unmarshal(data, &response))
		require(response.Status == status, "unexpected model response")
		var prediction model.Output
		if status == 200 {
			must(json.Unmarshal(response.Body, &prediction))
			require(prediction.Digest == digest, "model release digest mismatch")
		}
		headers, e := abi.ToHTTP(response.Headers)
		must(e)
		record, _ := json.Marshal(map[string]any{"kind": "phase09_sample", "workload": label, "trial": trial, "client_ns": elapsed.Nanoseconds(), "model_load_ns": headers.Get("X-Model-Load-Ns"), "status": status, "probability": prediction.Probability, "digest": prediction.Digest})
		fmt.Println(string(record))
		return prediction
	}
	generation := 0
	for trial := 0; trial < 5; trial++ {
		// Valid custom section gives each trial a distinct artifact digest. Validator
		// compilation occurs elsewhere; this executor has not compiled that digest.
		unique := append(bytes.Clone(code), 0, 3, 1, 'p', byte(trial))
		id := fmt.Sprintf("sensor-code-%d", trial)
		upload(id, "code", unique)
		data := api.call("POST", "/v1/releases", management, control.Release{ID: id, Endpoint: "sensor", Artifact: id, Config: "sensor-config", Model: "sensor-model", ABI: "function-abi-v1"}, 200)
		var release control.Release
		must(json.Unmarshal(data, &release))
		require(release.ModelDigest == checksum, "release missing digest")
		api.call("PUT", "/v1/endpoints/sensor/active", management, map[string]any{"Release": id, "Expected": generation}, 200)
		generation++
		got := invoke("cold-code-and-model", trial, body, 200, checksum)
		require(math.Abs(got.Probability-expected) < 1e-12, "platform parity")
		for n := 0; n < 8; n++ {
			got = invoke("warm-code-fresh-model", trial, body, 200, checksum)
			require(math.Abs(got.Probability-expected) < 1e-12, "warm parity")
		}
	}
	// Statistical perturbations use fixed-size input; their labels/quality remain
	// in the offline experiment. These observations measure only server latency.
	for trial := 0; trial < 5; trial++ {
		shifted := in
		shifted.Features = append([]model.Feature(nil), in.Features...)
		v := 100.
		shifted.Features[0].Value = &v
		payload, _ := json.Marshal(shifted)
		invoke("distribution-shift", trial, payload, 200, checksum)
		shifted.Features[0].Name = "temperature_f"
		payload, _ = json.Marshal(shifted)
		invoke("unit-change-rejected", trial, payload, 400, "")
		shifted = in
		shifted.Features = append([]model.Feature(nil), in.Features...)
		shifted.Features[0], shifted.Features[1] = shifted.Features[1], shifted.Features[0]
		payload, _ = json.Marshal(shifted)
		invoke("reorder-rejected", trial, payload, 400, "")
	}
	// Deliberately bad deployment changes threshold, not trained coefficients.
	bad := bytes.Replace(raw, []byte(`"threshold":0.2`), []byte(`"threshold":0.99`), 1)
	require(!bytes.Equal(raw, bad), "bad-model mutation absent")
	upload("sensor-bad", "model", bad)
	badDigest := fmt.Sprintf("%x", sha256.Sum256(bad))
	api.call("POST", "/v1/releases", management, control.Release{ID: "sensor-bad", Endpoint: "sensor", Artifact: "sensor-code-4", Config: "sensor-config", Model: "sensor-bad", ABI: "function-abi-v1"}, 200)
	api.call("PUT", "/v1/endpoints/sensor/active", management, map[string]any{"Release": "sensor-bad", "Expected": generation}, 200)
	generation++
	badResult := invoke("bad-model", 0, body, 200, badDigest)
	require(!badResult.Anomaly, "bad model did not change decision")
	api.call("PUT", "/v1/endpoints/sensor/active", management, map[string]any{"Release": "sensor-code-4", "Expected": generation, "Rollback": true}, 200)
	restored := invoke("rollback", 0, body, 200, checksum)
	require(restored.Anomaly && math.Abs(restored.Probability-expected) < 1e-12, "rollback failed")
	metrics := api.call("GET", "/v1/model-metrics", management, nil, 200)
	var summaries []model.Summary
	must(json.Unmarshal(metrics, &summaries))
	found := false
	for _, s := range summaries {
		if s.Digest == checksum {
			require(s.Accepted == 51 && s.Rejected == 10 && s.FeatureBuckets != nil, "model metrics reconciliation")
			found = true
		}
	}
	require(found, "missing model metrics")
	fmt.Println("PHASE09_MODEL_METRICS", string(metrics))
	fmt.Println("PASS Phase 9 real trained Wasm, five cold/warm trials, unit/order failures, model digest binding and actual rollback")
}
