// The trained model executes entirely in this Go/WASI guest. Each invocation
// loads its release-bound bundle afresh; compiled code may be cached by the host.
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"rooklet.local/rooklet/internal/model"
	sdk "rooklet.local/rooklet/sdk/go"
	"strconv"
	"time"
)

func main() {
	start := time.Now()
	digest := os.Getenv("APP_MODEL_DIGEST")
	bundle, e := model.Load([]byte(os.Getenv("APP_MODEL_BUNDLE")), digest)
	load := time.Since(start)
	if e != nil {
		os.Exit(1)
	}
	e = sdk.Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "method_not_allowed", 405)
			return
		}
		raw, e := io.ReadAll(io.LimitReader(r.Body, model.MaxInputBytes+1))
		var input model.Input
		if e != nil || model.StrictJSON(raw, model.MaxInputBytes, &input) != nil {
			http.Error(w, "model_contract_invalid", 400)
			return
		}
		p, e := bundle.Predict(input)
		if e != nil {
			http.Error(w, "model_contract_invalid", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Model-Load-Ns", strconv.FormatInt(load.Nanoseconds(), 10))
		_ = json.NewEncoder(w).Encode(model.Output{Version: bundle.Version, Digest: digest, Probability: p, Anomaly: p >= bundle.Threshold})
	}))
	if e != nil {
		os.Exit(1)
	}
}
