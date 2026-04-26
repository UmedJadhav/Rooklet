package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"rooklet.local/rooklet/internal/identity"
	"testing"
	"time"
)

func TestExportPaginationAndProjectRemoval(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	for i := 0; i < 101; i++ {
		if e := s.Store.CreateVersion(ctx, sc, fmt.Sprintf("v%d", i), "config", "{}", fmt.Sprintf("key%d", i)); e != nil {
			t.Fatal(e)
		}
	}
	h := &HTTP{service: s}
	p := identity.Principal{Scope: identity.Scope{Tenant: sc.Tenant, Project: sc.Project}, Purpose: "management", Role: "owner", TenantAdmin: true}
	call := func(path string) map[string]any {
		r := httptest.NewRequest("GET", path, nil)
		r = r.WithContext(context.WithValue(ctx, principalKey{}, p))
		w := httptest.NewRecorder()
		h.exportAccount(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var out map[string]any
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		return out
	}
	page := call("/v1/export?section=Versions")["Versions"].(map[string]any)
	if !page["HasMore"].(bool) || len(page["Items"].([]any)) != 100 {
		t.Fatal(page)
	}
	page = call(page["Continuation"].(string))["Versions"].(map[string]any)
	if page["HasMore"].(bool) || len(page["Items"].([]any)) != 1 {
		t.Fatal(page)
	}
	if _, e := s.Store.db.Exec("INSERT INTO project_removals VALUES(?,?,?,'pending')", sc.Tenant, sc.Project, time.Now().Add(-2*time.Minute).UnixMilli()); e != nil {
		t.Fatal(e)
	}
	if e := s.Store.CreateVersion(ctx, sc, "late", "config", "{}", "late"); e != ErrNotFound {
		t.Fatal(e)
	}
	if e := s.removeProjects(ctx); e != nil {
		t.Fatal(e)
	}
	projects, e := s.Store.Projects(ctx, sc.Tenant)
	if e != nil || len(projects) != 0 {
		t.Fatal(projects, e)
	}
	if e = s.Store.CreateProject(ctx, sc, "recreate"); e != ErrNotFound {
		t.Fatal(e)
	}
}
func TestConfigurableLogRetentionAndPaging(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	s.Store.LogRetention = time.Hour
	for i := 0; i < 3; i++ {
		at := time.Now().UnixMilli()
		if i == 0 {
			at = time.Now().Add(-2 * time.Hour).UnixMilli()
		}
		if _, e := s.Store.db.Exec("INSERT INTO execution_records(tenant,project,id,code,micros,logs,at) VALUES(?,?,?,'failed',1,'safe',?)", sc.Tenant, sc.Project, fmt.Sprint(i), at); e != nil {
			t.Fatal(e)
		}
	}
	rows, e := s.Store.RecordPage(ctx, sc, 0, true)
	if e != nil || len(rows) != 2 {
		t.Fatal(rows, e)
	}
	older, e := s.Store.RecordPage(ctx, sc, rows[0].Sequence, true)
	if e != nil || len(older) != 1 || older[0].ID != rows[1].ID {
		t.Fatal(older, e)
	}
}
