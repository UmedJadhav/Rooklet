package control

import (
	"context"
	"net/http"
)

// Called only after provider authentication, before project membership selection.
func (h *HTTP) customerIdentity(w http.ResponseWriter, r *http.Request, subject string) {
	if r.Method == "GET" {
		out, e := h.identity.Organizations(r.Context(), subject)
		reply(w, out, e)
		return
	}
	var in struct{}
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	tenant, e := h.identity.Onboard(r.Context(), subject)
	if e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	if e = h.service.Store.BootstrapTenant(r.Context(), tenant); e == nil {
		e = h.service.Store.CreateProject(r.Context(), Scope{tenant, "default"}, "onboarding")
	}
	reply(w, Scope{tenant, "default"}, e)
}
func (h *HTTP) projects(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.TenantAdmin {
		reply(w, nil, ErrNotFound)
		return
	}
	if r.Method == "GET" {
		out, e := h.service.Store.Projects(r.Context(), p.Scope.Tenant)
		reply(w, out, e)
		return
	}
	if !p.Allows("admin") {
		reply(w, nil, ErrNotFound)
		return
	}
	var in struct{ ID string }
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	sc := Scope{p.Scope.Tenant, in.ID}
	reply(w, sc, h.service.Store.CreateProject(r.Context(), sc, r.Header.Get("Idempotency-Key")))
}
func (s *Store) Projects(ctx context.Context, tenant string) ([]string, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT id FROM projects WHERE tenant=? ORDER BY id LIMIT 100", tenant)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
func (h *HTTP) me(w http.ResponseWriter, r *http.Request) { reply(w, principal(r), nil) }
func (h *HTTP) serviceStatus(w http.ResponseWriter, r *http.Request) {
	var stopped bool
	e := h.service.Store.db.QueryRowContext(r.Context(), "SELECT stopped FROM usage_switch WHERE id=1").Scan(&stopped)
	reply(w, map[string]any{"AdmissionStopped": stopped, "MockPayments": h.billing != nil, "LogRetentionSeconds": int64(h.service.Store.retention().Seconds()), "SupportAndAbuse": "Contact the operator who supplied this local demo; no staffed public service is configured.", "Status": "Local PoC; inspect regional readiness for deployment-specific status."}, e)
}
