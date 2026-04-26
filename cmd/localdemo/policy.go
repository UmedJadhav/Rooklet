//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"rooklet.local/rooklet/internal/prewarm"
)

// Read actual controlplane observations from the inherited Wasm journey. These
// records contain model proposals, never evidence of model-selected execution.
func policyDemo(api *demoAPI, management string) {
	raw := api.call("GET", "/v1/policy-shadow", management, nil, 200)
	var records []prewarm.Record
	must(json.Unmarshal(raw, &records))
	require(len(records) >= 62, "policy shadow missing real invocation observations")
	missing, drift, cold, warm := 0, 0, 0, 0
	for _, r := range records {
		require(r.Decision.Mode == "shadow" && r.Decision.Baseline == "no-prewarm" && !r.Decision.Applied && !r.Decision.Allowed, "shadow affected service")
		require(r.Decision.Version == prewarm.Version && len(r.ModelDigest) == 64, "policy version absent")
		require(!r.Features.AvailableAt.After(r.At), "feature from future")
		if r.Decision.Reason == "missing" {
			missing++
		}
		if r.Decision.Reason == "drift" {
			drift++
		}
		if r.CompileNanos > 0 {
			cold++
		}
		if r.CacheHit {
			warm++
		}
		record, _ := json.Marshal(r)
		fmt.Println("PHASE10_SHADOW", string(record))
	}
	require(missing > 0, "missing-feature fallback not exercised")
	require(drift > 0, "synthetic-to-real drift not detected")
	require(cold >= 5 && warm >= 40, "actual cold/warm observations absent")
	fmt.Printf("PASS Phase 10 actual service shadow: records=%d missing=%d drift=%d cold=%d warm=%d; applied=0; no canary\n", len(records), missing, drift, cold, warm)
}
