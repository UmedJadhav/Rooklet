//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/billing"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/usage"
	"time"
)

func customerDemo(base *demoAPI, owner string, wasm []byte, digest string) {
	var scope control.Scope
	must(json.Unmarshal(base.call("POST", "/v1/onboard", owner, struct{}{}, 200), &scope))
	require(scope.Tenant != "", "onboarding scope absent")
	api := *base
	api.tenant = scope.Tenant
	api.sequence = 10000
	api.call("POST", "/v1/projects", owner, map[string]string{"ID": "project"}, 200)
	api.call("GET", "/v1/projects", owner, nil, 200)
	api.call("POST", "/v1/endpoints", owner, map[string]string{"ID": "hello"}, 200)
	api.call("POST", "/v1/versions", owner, map[string]string{"ID": "config", "Kind": "config", "Value": "{}"}, 200)
	api.call("POST", "/v1/artifacts", owner, map[string]any{"ID": "code", "Kind": "code", "Digest": digest, "Size": len(wasm)}, 200)
	api.call("PUT", "/v1/artifacts/code/bytes", owner, wasm, 200)
	api.call("POST", "/v1/artifacts/code/finalize", owner, nil, 200)
	for _, id := range []string{"first", "second"} {
		api.call("POST", "/v1/releases", owner, control.Release{ID: id, Endpoint: "hello", Artifact: "code", Config: "config", ABI: "function-abi-v1"}, 200)
	}
	api.call("POST", "/v1/releases/first/preview", owner, abi.Request{Method: "GET", EscapedPath: "/env"}, 200)
	api.call("PUT", "/v1/endpoints/hello/active", owner, map[string]any{"Release": "first", "Expected": 0}, 200)
	token := api.token(owner, "invocation", "hello")
	api.call("POST", "/v1/invoke/hello", token, abi.Request{Method: "GET", EscapedPath: "/env"}, 200)
	api.call("PUT", "/v1/endpoints/hello/active", owner, map[string]any{"Release": "second", "Expected": 1}, 200)
	api.call("PUT", "/v1/endpoints/hello/active", owner, map[string]any{"Release": "first", "Expected": 2, "Rollback": true}, 200)
	api.call("GET", "/v1/logs", owner, nil, 200)
	api.call("POST", "/v1/billing/checkout", owner, struct{}{}, 200)
	now := time.Now().Unix()
	failed := billing.Event{ID: "customer-failed", Kind: "failed", Sequence: 1, At: now}
	api.call("POST", "/v1/billing/mock-event", owner, failed, 200)
	api.call("POST", "/v1/invoke/hello", token, abi.Request{Method: "GET", EscapedPath: "/env"}, 200)
	api.call("POST", "/v1/billing/mock-event", owner, billing.Event{ID: "customer-paid", Kind: "paid", Sequence: 3, At: now}, 200)
	credit := billing.Event{ID: "customer-credit", Kind: "credit", Sequence: 2, Amount: 1, At: now}
	for range 3 {
		api.call("POST", "/v1/billing/mock-event", owner, credit, 200)
	}
	var invoice billing.Invoice
	must(json.Unmarshal(api.call("GET", "/v1/billing", owner, nil, 200), &invoice))
	require(invoice.Charges == 2 && invoice.Credits == 1 && invoice.Due == 1 && invoice.State == "active", "mock invoice did not reconcile")
	var report usage.Report
	must(json.Unmarshal(api.call("GET", "/v1/usage", owner, nil, 200), &report))
	require(report.Metered == 2 && report.Admitted == 3 && report.Terminal == 3 && report.Reserved == 0, "customer lifecycle mismatch")
	api.call("POST", "/v1/budgets", owner, map[string]any{"Cap": 2}, 200)
	api.call("POST", "/v1/invoke/hello", token, abi.Request{Method: "GET", EscapedPath: "/env"}, 429)
	api.call("GET", "/v1/export", owner, nil, 200)
	api.call("POST", "/v1/tokens/revoke", owner, map[string]string{"Token": token}, 200)
	api.call("POST", "/v1/invoke/hello", token, abi.Request{Method: "GET", EscapedPath: "/env"}, 404)
	api.call("DELETE", "/v1/project", owner, nil, 200)
	api.call("POST", "/v1/endpoints", owner, map[string]string{"ID": "after-delete"}, 404)
	api.call("DELETE", "/v1/tenant", owner, nil, 200)
	api.call("GET", "/v1/projects", owner, nil, 404)
	fmt.Println("PASS Phase 12 provider-mock onboarding, project, upload, preview, publish, invoke, rollback, logs, durable usage, triple/out-of-order mock payment, reconciled invoice, budget denial, export, token revocation and deletion")
}
