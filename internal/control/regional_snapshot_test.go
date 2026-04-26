package control

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/remote"
)

func TestRegionalSnapshotRequiresProfileAndContainsOneGeneration(t *testing.T) {
	s, sc := regionalFixture(t)
	ctx := context.Background()
	for _, id := range []string{"r-one", "r-two"} {
		prepareBoth(t, s, sc, id)
	}
	for i, step := range []struct {
		release string
		percent int
	}{{"r-one", 100}, {"r-two", 25}} {
		if _, err := s.Store.ShiftRegion(ctx, sc, "endpoint", step.release, step.percent, int64(i), false, step.release); err != nil {
			t.Fatal(err)
		}
	}
	h := &HTTP{service: s, scope: sc}
	call := func(region, profile string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", "https://control/worker/snapshot/endpoint?region="+region, nil)
		request.SetPathValue("id", "endpoint")
		request.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{}}}}
		request.Header.Set("X-Rooklet-Runtime", profile)
		request.Header.Set("Authorization", "Bearer test-credential")
		request = request.WithContext(context.WithValue(ctx, principalKey{}, identity.Principal{Purpose: "invocation", Resource: "endpoint"}))
		out := httptest.NewRecorder()
		h.runtimeSnapshot(out, request)
		return out
	}
	if out := call("home", ""); out.Code != 400 {
		t.Fatal("old runtime admitted", out.Code, out.Body.String())
	}
	if out := call("forbidden", remote.RegionalProfile); out.Code != 400 {
		t.Fatal(out.Code)
	}
	out := call("home", remote.RegionalProfile)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	var snapshot remote.Snapshot
	if err := json.Unmarshal(out.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 2 || snapshot.Home != "home" || snapshot.Failover != "away" || snapshot.Candidate == nil || snapshot.Candidate.Generation != 2 || snapshot.Percent != 25 {
		t.Fatal(snapshot)
	}
}
