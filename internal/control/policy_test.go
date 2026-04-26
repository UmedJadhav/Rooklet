package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/prewarm"
	"testing"
	"time"
)

func TestPolicySnapshotAuthorization(t *testing.T) {
	s, sc := service(t)
	now := time.Now()
	s.PolicyShadow.Observe(prewarm.Key{Tenant: sc.Tenant, Project: sc.Project, Artifact: "code"}, prewarm.Observation{Start: now, End: now})
	ids, err := identity.Open(filepath.Join(t.TempDir(), "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ids.Close()
	ctx := context.Background()
	for _, tenant := range []string{sc.Tenant, "other"} {
		if err = ids.Bootstrap(ctx, tenant, "owner-"+tenant); err != nil {
			t.Fatal(err)
		}
	}
	h, err := NewSecureHTTP(s, ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(h)
	defer server.Close()
	for _, tc := range []struct {
		tenant, project, purpose string
		status, count            int
	}{
		{sc.Tenant, sc.Project, "management", 200, 1},
		{"other", sc.Project, "management", 200, 0},
		{sc.Tenant, "other", "management", 200, 0},
		{sc.Tenant, sc.Project, "invocation", 404, 0},
	} {
		p, err := ids.Member(ctx, "owner-"+tc.tenant, identity.Scope{Tenant: tc.tenant, Project: tc.project})
		if err != nil {
			t.Fatal(err)
		}
		resource := ""
		if tc.purpose == "invocation" {
			resource = "endpoint"
		}
		token, err := ids.Issue(ctx, p, tc.purpose, resource, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest("GET", server.URL+"/v1/policy-shadow", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Tenant-ID", sc.Tenant)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != tc.status {
			t.Fatal(tc, res.StatusCode)
		}
		if tc.status == 200 {
			var records []prewarm.Record
			if err = json.NewDecoder(res.Body).Decode(&records); err != nil {
				t.Fatal(err)
			}
			if len(records) != tc.count {
				t.Fatal(tc, records)
			}
		}
		res.Body.Close()
	}
}
