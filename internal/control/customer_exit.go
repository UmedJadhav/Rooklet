package control

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (h *HTTP) exportAccount(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.Allows("admin") {
		reply(w, nil, ErrNotFound)
		return
	}
	after := int64(0)
	if r.URL.Query().Has("after") {
		v, e := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if e != nil || v < 0 {
			reply(w, nil, ErrInvalid)
			return
		}
		after = v
	}
	selected := r.URL.Query().Get("section")
	if after > 0 && selected == "" {
		reply(w, nil, ErrInvalid)
		return
	}
	// Each section has an explicit continuation; exports never silently truncate.
	result := map[string]any{"Notice": "Artifact bytes use authenticated artifact download. Usage events use paginated /v1/usage per project. Secrets are excluded. Mock accounting is retained after deletion for reconciliation.", "Tenant": p.Scope.Tenant}
	sections := []struct{ name, query string }{{"Projects", "SELECT id FROM projects WHERE tenant=? ORDER BY id LIMIT 100"}, {"Endpoints", "SELECT project,id,active,previous,generation FROM endpoints WHERE tenant=? ORDER BY project,id LIMIT 1000"}, {"Artifacts", "SELECT project,id,digest,size,kind,state FROM artifacts WHERE tenant=? ORDER BY project,id LIMIT 1000"}, {"Releases", "SELECT project,id,endpoint,artifact,digest,abi,config,model,deleted FROM releases WHERE tenant=? ORDER BY project,id LIMIT 1000"}, {"Versions", "SELECT project,id,kind,CASE WHEN kind='config' THEN value ELSE '[secret excluded]' END value FROM versions WHERE tenant=? ORDER BY project,id LIMIT 1000"}, {"Deployments", "SELECT project,endpoint,generation,release,reason FROM deployments WHERE tenant=? ORDER BY project,endpoint,generation LIMIT 1000"}}
	if h.billing != nil {
		sections = append(sections, struct{ name, query string }{"PaymentEvents", "SELECT id,data,applied FROM billing_events WHERE tenant=? ORDER BY id"}, struct{ name, query string }{"Credits", "SELECT id,amount FROM billing_credits WHERE tenant=? ORDER BY id"})
	}
	found := selected == ""
	for _, section := range sections {
		if selected != "" && selected != section.name {
			continue
		}
		found = true
		query := strings.Split(section.query, " ORDER BY")[0]
		query = strings.Replace(query, "SELECT ", "SELECT rowid AS Cursor,", 1) + " AND rowid>? ORDER BY rowid LIMIT 101"
		rows, e := h.service.Store.db.QueryContext(r.Context(), query, p.Scope.Tenant, after)
		if e != nil {
			reply(w, nil, e)
			return
		}
		columns, e := rows.Columns()
		if e != nil {
			rows.Close()
			reply(w, nil, e)
			return
		}
		items := []map[string]any{}
		for rows.Next() {
			values := make([]any, len(columns))
			ptrs := make([]any, len(columns))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if e = rows.Scan(ptrs...); e != nil {
				rows.Close()
				reply(w, nil, e)
				return
			}
			item := map[string]any{}
			for i, key := range columns {
				item[key] = values[i]
				if data, ok := values[i].([]byte); ok && key == "data" && json.Valid(data) {
					item[key] = json.RawMessage(data)
				}
			}
			items = append(items, item)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			reply(w, nil, e)
			return
		}
		more := len(items) > 100
		if more {
			items = items[:100]
		}
		next := int64(0)
		if more {
			next = items[len(items)-1]["Cursor"].(int64)
		}
		result[section.name] = map[string]any{"Items": items, "HasMore": more, "Next": next, "Continuation": "/v1/export?section=" + section.name + "&after=" + strconv.FormatInt(next, 10)}
	}
	if !found {
		reply(w, nil, ErrInvalid)
		return
	}
	if h.billing != nil {
		invoice, e := h.billing.Invoice(r.Context(), p.Scope.Tenant)
		if e != nil {
			reply(w, nil, e)
			return
		}
		result["MockInvoice"] = invoice
	}
	reply(w, result, nil)
}
func (h *HTTP) deleteProject(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Allows("admin") {
		reply(w, nil, ErrNotFound)
		return
	}
	sc := h.requestScope(r)
	_, e := h.service.Store.db.ExecContext(r.Context(), "INSERT INTO project_removals VALUES(?,?,?,'pending') ON CONFLICT DO NOTHING", sc.Tenant, sc.Project, time.Now().UnixMilli())
	reply(w, map[string]string{"Status": "removal_started", "Policy": "New API admissions stop now; cached remote grants expire within 60 seconds, then maintenance erases project payloads. Accounting is retained."}, e)
}

// Project removal waits beyond snapshot/grant and invocation lifetimes. The
// tombstone fences new metadata writes while maintenance retries object deletion.
func (s *Service) removeProjects(ctx context.Context) error {
	rows, e := s.Store.db.QueryContext(ctx, "SELECT tenant,project FROM project_removals WHERE status='pending' AND started<? LIMIT 20", time.Now().Add(-time.Minute).UnixMilli())
	if e != nil {
		return e
	}
	var scopes []Scope
	for rows.Next() {
		var sc Scope
		if e = rows.Scan(&sc.Tenant, &sc.Project); e != nil {
			rows.Close()
			return e
		}
		scopes = append(scopes, sc)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, sc := range scopes {
		// Serialize deletion with regional preparation and publication.
		select {
		case s.regionalIO <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		e = s.removeProject(ctx, sc)
		<-s.regionalIO
		if e != nil {
			return e
		}
	}
	return nil
}
func (s *Service) removeProject(ctx context.Context, sc Scope) error {
	if _, e := s.Store.db.ExecContext(ctx, "UPDATE artifacts SET state='deleting',fence=fence+1,lease=0 WHERE tenant=? AND project=? AND state<>'deleted'", sc.Tenant, sc.Project); e != nil {
		return e
	}
	rows, e := s.Store.db.QueryContext(ctx, "SELECT "+artifactColumns+" FROM artifacts WHERE tenant=? AND project=? AND state='deleting' LIMIT 100", sc.Tenant, sc.Project)
	if e != nil {
		return e
	}
	var artifacts []Artifact
	for rows.Next() {
		a, e := scanArtifact(rows)
		if e != nil {
			rows.Close()
			return e
		}
		artifacts = append(artifacts, a)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, a := range artifacts {
		for _, region := range s.Regions {
			if e = region.Objects.Delete(ctx, objectKey(sc, a)); e != nil {
				return e
			}
		}
		if e = s.Objects.Delete(ctx, objectKey(sc, a)); e != nil {
			return e
		}
		if _, e = s.Store.db.ExecContext(ctx, "UPDATE artifacts SET state='deleted' WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, a.ID); e != nil {
			return e
		}
	}
	var n int
	if e = s.Store.db.QueryRowContext(ctx, "SELECT count(*) FROM artifacts WHERE tenant=? AND project=? AND state<>'deleted'", sc.Tenant, sc.Project).Scan(&n); e != nil || n > 0 {
		return e
	}
	tx, e := s.Store.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, table := range []string{"regional_failures", "regional_readiness", "regional_rollout", "regional_policy", "execution_records", "secret_audit", "pins", "outbox", "audit", "idempotency", "deployments", "releases", "versions", "artifacts", "endpoints"} {
		if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE tenant=? AND project=?", sc.Tenant, sc.Project); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, "DELETE FROM projects WHERE tenant=? AND id=?", sc.Tenant, sc.Project); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE project_removals SET status='removed' WHERE tenant=? AND project=?", sc.Tenant, sc.Project); e != nil {
		return e
	}
	return tx.Commit()
}
