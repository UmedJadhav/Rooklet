package control

import (
	"net/http"
	"rooklet.local/rooklet/internal/usage"
	"strconv"
)

func (h *HTTP) usageReport(w http.ResponseWriter, r *http.Request) {
	sc := h.requestScope(r)
	after := int64(0)
	var e error
	if r.URL.Query().Has("after") {
		after, e = strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if e != nil || after < 0 {
			reply(w, nil, ErrInvalid)
			return
		}
	}
	out, e := h.service.Store.Usage.Report(r.Context(), sc.Tenant, sc.Project, after)
	reply(w, out, e)
}
func (h *HTTP) workerUsage(w http.ResponseWriter, r *http.Request) {
	var in usage.Request
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	if (in.Reserve == nil) == (in.Event == nil) {
		reply(w, nil, ErrInvalid)
		return
	}
	var m usage.Meta
	if in.Reserve != nil {
		m = *in.Reserve
	} else {
		m = in.Event.Meta
	}
	p := principal(r)
	if m.Tenant != p.Scope.Tenant || m.Project != p.Scope.Project || m.Endpoint != p.Resource || m.Preview {
		reply(w, nil, ErrNotFound)
		return
	}
	var e error
	if in.Reserve != nil {
		var removed int
		if e := h.service.Store.db.QueryRowContext(r.Context(), "SELECT count(*) FROM project_removals WHERE tenant=? AND project=?", m.Tenant, m.Project).Scan(&removed); e != nil || removed > 0 {
			reply(w, nil, ErrNotFound)
			return
		}
		release, err := h.service.Store.Release(r.Context(), h.requestScope(r), m.Release)
		if err != nil || release.Endpoint != m.Endpoint {
			reply(w, nil, ErrNotFound)
			return
		}
	}
	if in.Reserve != nil {
		e = h.service.Store.Usage.Reserve(r.Context(), m)
	} else {
		e = h.service.Store.Usage.Ingest(r.Context(), *in.Event)
	}
	if e == usage.ErrLimit {
		e = ErrBusy
	}
	if e == usage.ErrConflict {
		e = ErrConflict
	}
	reply(w, nil, e)
}
func (h *HTTP) budgets(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.TenantAdmin {
		reply(w, nil, ErrNotFound)
		return
	}
	if r.Method == "POST" {
		if !p.Allows("admin") {
			reply(w, nil, ErrNotFound)
			return
		}
		var in struct {
			Release string
			Cap     int64
		}
		if e := decode(w, r, &in); e != nil {
			reply(w, nil, e)
			return
		}
		project := ""
		if in.Release != "" {
			if _, e := h.service.Store.Release(r.Context(), h.requestScope(r), in.Release); e != nil {
				reply(w, nil, e)
				return
			}
			project = p.Scope.Project
		}
		reply(w, nil, h.service.Store.Usage.SetCap(r.Context(), p.Scope.Tenant, project, in.Release, in.Cap))
		return
	}
	out, e := h.service.Store.Usage.Budgets(r.Context(), p.Scope.Tenant)
	reply(w, out, e)
}
