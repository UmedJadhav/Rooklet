package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/billing"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/invocation"
	"rooklet.local/rooklet/internal/validator"
	"strconv"
	"strings"
	"time"
)

// HTTP is a development management transport with a host-configured bearer token
// bound to exactly one scope. Phase 6 replaces this with identity/role grants.
// Neither tenant headers nor caller-supplied object paths select authority.
type HTTP struct {
	billing       *billing.Store
	OperatorToken string
	service       *Service
	scope         Scope
	token         string
	slots         chan struct{}
	mux           *http.ServeMux
	identity      *identity.Store
	provider      identity.Authenticator
}

func NewHTTP(s *Service, scope Scope, token string) (*HTTP, error) {
	if !validScope(scope) || len(token) < 32 {
		return nil, ErrInvalid
	}
	h := &HTTP{service: s, scope: scope, token: token, slots: make(chan struct{}, 8), mux: http.NewServeMux()}
	h.routes()
	return h, nil
}

// NewSecureHTTP is the multi-tenant production transport. TLS is mandatory.
func NewSecureHTTP(s *Service, authority *identity.Store, provider identity.Authenticator) (*HTTP, error) {
	if s == nil || authority == nil {
		return nil, ErrInvalid
	}
	if provider != nil {
		if e := authority.BindIssuer(context.Background(), provider.IssuerID()); e != nil {
			return nil, e
		}
	}
	h := &HTTP{service: s, identity: authority, provider: provider, slots: make(chan struct{}, 8), mux: http.NewServeMux()}
	h.routes()
	h.mux.HandleFunc("GET /v1/me", h.me)
	h.mux.HandleFunc("GET /v1/status", h.serviceStatus)
	h.mux.HandleFunc("GET /v1/export", h.exportAccount)
	h.mux.HandleFunc("DELETE /v1/project", h.deleteProject)
	h.mux.HandleFunc("GET /v1/usage", h.usageReport)
	if _, mock := provider.(*identity.MockProvider); mock {
		var e error
		h.billing, e = billing.New(s.Store.db)
		if e != nil {
			return nil, e
		}
		h.mux.HandleFunc("GET /v1/billing", h.invoice)
		h.mux.HandleFunc("POST /v1/billing/checkout", h.payment)
		h.mux.HandleFunc("POST /v1/billing/mock-event", h.payment)
		h.mux.HandleFunc("POST /v1/billing/webhook", h.payment)
	}
	h.mux.HandleFunc("GET /v1/budgets", h.budgets)
	h.mux.HandleFunc("POST /v1/budgets", h.budgets)
	h.mux.HandleFunc("POST /worker/usage/{id}", h.workerUsage)
	h.mux.HandleFunc("GET /v1/projects", h.projects)
	h.mux.HandleFunc("POST /v1/projects", h.projects)
	h.mux.HandleFunc("POST /v1/tokens", h.issueToken)
	h.mux.HandleFunc("POST /v1/tokens/rotate", h.rotateToken)
	h.mux.HandleFunc("POST /v1/tokens/revoke", h.revokeToken)
	h.mux.HandleFunc("PUT /v1/members", h.setMember)
	h.mux.HandleFunc("POST /v1/secrets", h.saveSecret)
	h.mux.HandleFunc("GET /v1/logs", h.logs)
	h.mux.HandleFunc("GET /v1/metrics", h.metrics)
	h.mux.HandleFunc("GET /v1/model-metrics", h.modelMetrics)
	h.mux.HandleFunc("GET /v1/policy-shadow", h.policyShadow)
	h.mux.HandleFunc("GET /v1/secrets/audit", h.secretAudit)
	h.mux.HandleFunc("POST /v1/invoke/{id}", h.invoke)
	h.mux.HandleFunc("GET /worker/artifacts/{id}", h.read)
	h.mux.HandleFunc("GET /worker/snapshot/{id}", h.runtimeSnapshot)
	h.mux.HandleFunc("GET /worker/events/{id}", h.runtimeEvent)
	h.mux.HandleFunc("DELETE /v1/tenant", h.deleteTenant)
	h.mux.HandleFunc("POST /v1/emergency", h.emergency)
	return h, nil
}
func (h *HTTP) routes() {
	h.mux.HandleFunc("PUT /v1/endpoints/{id}/residency", h.residency)
	h.mux.HandleFunc("PUT /v1/endpoints/{id}/traffic", h.shiftRegion)
	h.mux.HandleFunc("POST /v1/releases/{id}/regions/{region}/prepare", h.prepareRegion)
	h.mux.HandleFunc("GET /v1/releases/{id}/regions", h.regionalStatus)
	h.mux.HandleFunc("POST /v1/endpoints", h.endpoint)
	h.mux.HandleFunc("GET /v1/endpoints", h.endpoints)
	h.mux.HandleFunc("GET /v1/endpoints/{id}", h.getEndpoint)
	h.mux.HandleFunc("POST /v1/versions", h.version)
	h.mux.HandleFunc("POST /v1/artifacts", h.allocate)
	h.mux.HandleFunc("PUT /v1/artifacts/{id}/bytes", h.upload)
	h.mux.HandleFunc("GET /v1/artifacts/{id}/bytes", h.read)
	h.mux.HandleFunc("GET /v1/artifacts/{id}", h.artifact)
	h.mux.HandleFunc("POST /v1/artifacts/{id}/finalize", h.finalize)
	h.mux.HandleFunc("POST /v1/releases", h.createRelease)
	h.mux.HandleFunc("GET /v1/releases/{id}", h.getRelease)
	h.mux.HandleFunc("DELETE /v1/releases/{id}", h.deleteRelease)
	h.mux.HandleFunc("POST /v1/releases/{id}/preview", h.preview)
	h.mux.HandleFunc("PUT /v1/endpoints/{id}/active", h.publish)
}
func (h *HTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS != nil && serveConsole(w, r) {
		return
	}
	correlation := rand.Text()
	w.Header().Set("X-Correlation-ID", correlation)
	if h.identity == nil && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.token)) != 1 {
		reply(w, nil, ErrNotFound)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		reply(w, nil, ErrBusy)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, correlationKey{}, correlation)
	if r.URL.Path == "/operator/emergency" && r.Method == "POST" {
		if r.TLS == nil || len(h.OperatorToken) < 32 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.OperatorToken)) != 1 {
			reply(w, nil, ErrNotFound)
			return
		}
		var in struct{ Stopped bool }
		if e := decode(w, r, &in); e != nil {
			reply(w, nil, e)
			return
		}
		reply(w, in, h.service.Store.Usage.Stop(ctx, in.Stopped))
		return
	}
	if h.identity != nil {
		if r.TLS == nil {
			reply(w, nil, ErrNotFound)
			return
		}
		credential, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			reply(w, nil, ErrNotFound)
			return
		}
		if (r.Method == "POST" && r.URL.Path == "/v1/onboard") || (r.Method == "GET" && r.URL.Path == "/v1/organizations") {
			if h.provider == nil || strings.HasPrefix(credential, "rk_") {
				reply(w, nil, ErrNotFound)
				return
			}
			subject, e := h.provider.Subject(ctx, credential)
			if e != nil {
				reply(w, nil, ErrNotFound)
				return
			}
			h.customerIdentity(w, r.WithContext(ctx), subject)
			return
		}
		p, e := h.identity.Authenticate(ctx, credential)
		if !strings.HasPrefix(credential, "rk_") && h.provider != nil {
			var subject string
			subject, e = h.provider.Subject(ctx, credential)
			if e == nil {
				p, e = h.identity.Member(ctx, subject, identity.Scope{Tenant: r.Header.Get("X-Tenant-ID"), Project: r.Header.Get("X-Project-ID")})
			}
		}
		if e == nil && r.URL.Path != "/v1/projects" && r.URL.Path != "/v1/export" && r.URL.Path != "/v1/tenant" && r.URL.Path != "/v1/usage" && !strings.HasPrefix(r.URL.Path, "/worker/usage/") {
			var removed int
			check := h.service.Store.db.QueryRowContext(ctx, "SELECT count(*) FROM project_removals WHERE tenant=? AND project=?", p.Scope.Tenant, p.Scope.Project).Scan(&removed)
			if check != nil || removed > 0 {
				reply(w, nil, ErrNotFound)
				return
			}
		}
		if e == nil && p.Purpose == "invocation" && r.Method == "POST" && r.URL.Path == "/worker/usage/"+p.Resource && len(r.TLS.VerifiedChains) > 0 {
			ctx = context.WithValue(ctx, principalKey{}, p)
			h.mux.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if e == nil && p.Purpose == "invocation" && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/invoke/") && strings.TrimPrefix(r.URL.Path, "/v1/invoke/") == p.Resource {
			if e = h.identity.Admit(ctx, p, "invocation", 120); e != nil {
				reply(w, nil, ErrBusy)
				return
			}
			ctx = context.WithValue(ctx, principalKey{}, p)
			h.mux.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if e == nil && p.Purpose == "invocation" && r.Method == "GET" && (r.URL.Path == "/worker/snapshot/"+p.Resource || r.URL.Path == "/worker/events/"+p.Resource) && len(r.TLS.VerifiedChains) > 0 {
			if e = h.identity.Admit(ctx, p, "snapshot", 600); e != nil {
				reply(w, nil, ErrBusy)
				return
			}
			ctx = context.WithValue(ctx, principalKey{}, p)
			h.mux.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if e == nil && p.Purpose == "artifact" && r.Method == "GET" && strings.TrimPrefix(r.URL.Path, "/worker/artifacts/") == p.Resource && len(r.TLS.VerifiedChains) > 0 {
			ctx = context.WithValue(ctx, principalKey{}, p)
			h.mux.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/worker/") || strings.HasPrefix(r.URL.Path, "/v1/invoke/") {
			reply(w, nil, ErrNotFound)
			return
		}
		action := "write"
		if r.Method == "GET" {
			action = "read"
		}
		if e != nil || !p.Allows(action) {
			reply(w, nil, ErrNotFound)
			return
		}
		if e = h.identity.Admit(ctx, p, "management", 600); e != nil {
			reply(w, nil, ErrBusy)
			return
		}
		ctx = context.WithValue(ctx, principalKey{}, p)
	}
	h.mux.ServeHTTP(w, r.WithContext(ctx))
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return ErrInvalid
	}
	if e := d.Decode(new(any)); e != io.EOF {
		return ErrInvalid
	}
	return nil
}
func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		status, code := 503, "temporarily_unavailable"
		var execution *invocation.Error
		switch {
		case errors.As(err, &execution):
			code = string(invocation.ErrorCode(err))
			switch invocation.ErrorCode(err) {
			case invocation.Timeout:
				status = 504
			case invocation.Cancelled:
				status = 499
			case invocation.QuotaRejected:
				status = 429
			case invocation.InvalidABI, invocation.InvalidArtifact:
				status = 422
			case invocation.GuestTrap:
				status = 502
			case invocation.WorkerUnavailable:
				status = 503
			default:
				status = 500
			}
		case errors.Is(err, executor.ErrBusy):
			status, code = 503, "capacity_unavailable"
		case errors.Is(err, executor.ErrFailed):
			status, code = 503, "worker_unavailable"
		case errors.Is(err, ErrNotFound):
			status, code = 404, "not_found"
		case errors.Is(err, ErrInvalid):
			status, code = 400, "invalid_request"
		case errors.Is(err, ErrConflict):
			status, code = 409, "conflict"
		case errors.Is(err, ErrInvalidArtifact), errors.Is(err, validator.ErrRejected):
			status, code = 422, "artifact_invalid"
		case errors.Is(err, ErrBusy):
			status, code = 429, "capacity_unavailable"
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}
func (h *HTTP) endpoint(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID string }
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	reply(w, map[string]string{"id": in.ID}, h.service.Store.CreateEndpoint(r.Context(), h.requestScope(r), in.ID, r.Header.Get("Idempotency-Key")))
}
func (h *HTTP) endpoints(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if r.URL.Query().Has("limit") {
		var e error
		limit, e = strconv.Atoi(r.URL.Query().Get("limit"))
		if e != nil {
			reply(w, nil, ErrInvalid)
			return
		}
	}
	out, e := h.service.Store.ListEndpoints(r.Context(), h.requestScope(r), r.URL.Query().Get("after"), limit)
	reply(w, out, e)
}
func (h *HTTP) getEndpoint(w http.ResponseWriter, r *http.Request) {
	out, e := h.service.Store.Endpoint(r.Context(), h.requestScope(r), r.PathValue("id"))
	reply(w, out, e)
}
func (h *HTTP) version(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID, Kind, Value string }
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	if h.identity != nil && in.Kind == "secret" {
		reply(w, nil, ErrInvalid)
		return
	}
	reply(w, map[string]string{"id": in.ID}, h.service.Store.CreateVersion(r.Context(), h.requestScope(r), in.ID, in.Kind, in.Value, r.Header.Get("Idempotency-Key")))
}
func (h *HTTP) allocate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID, Digest, Kind string
		Size             int64
	}
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	a, e := h.service.Store.Allocate(r.Context(), h.requestScope(r), in.ID, in.Digest, in.Kind, in.Size, r.Header.Get("Idempotency-Key"))
	reply(w, a, e)
}
func (h *HTTP) upload(w http.ResponseWriter, r *http.Request) {
	a, e := h.service.Store.Artifact(r.Context(), h.requestScope(r), r.PathValue("id"))
	if e != nil {
		reply(w, nil, e)
		return
	}
	if r.ContentLength != a.Size {
		reply(w, nil, ErrInvalid)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.Size)
	reply(w, nil, h.service.Upload(r.Context(), h.requestScope(r), a.ID, r.Body))
}
func (h *HTTP) read(w http.ResponseWriter, r *http.Request) {
	data, e := h.service.ReadArtifact(r.Context(), h.requestScope(r), r.PathValue("id"))
	if e != nil {
		reply(w, nil, e)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}
func (h *HTTP) artifact(w http.ResponseWriter, r *http.Request) {
	a, e := h.service.Store.Artifact(r.Context(), h.requestScope(r), r.PathValue("id"))
	reply(w, a, e)
}
func (h *HTTP) finalize(w http.ResponseWriter, r *http.Request) {
	reply(w, nil, h.service.Finalize(r.Context(), h.requestScope(r), r.PathValue("id")))
}
func (h *HTTP) createRelease(w http.ResponseWriter, r *http.Request) {
	var in Release
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	out, e := h.service.Store.CreateRelease(r.Context(), h.requestScope(r), in, r.Header.Get("Idempotency-Key"))
	reply(w, out, e)
}
func (h *HTTP) getRelease(w http.ResponseWriter, r *http.Request) {
	out, e := h.service.Store.Release(r.Context(), h.requestScope(r), r.PathValue("id"))
	reply(w, out, e)
}
func (h *HTTP) deleteRelease(w http.ResponseWriter, r *http.Request) {
	if _, e := h.service.Store.Release(r.Context(), h.requestScope(r), r.PathValue("id")); e != nil {
		reply(w, nil, e)
		return
	}
	reply(w, nil, h.service.Store.DeleteRelease(r.Context(), h.requestScope(r), r.PathValue("id"), r.Header.Get("Idempotency-Key")))
}
func (h *HTTP) preview(w http.ResponseWriter, r *http.Request) {
	var in abi.Request
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	out, e := h.service.Preview(r.Context(), h.requestScope(r), r.PathValue("id"), in)
	reply(w, out, e)
}
func (h *HTTP) publish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Release  string
		Expected int64
		Rollback bool
	}
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	var out Event
	var e error
	if in.Rollback {
		out, e = h.service.Store.Rollback(r.Context(), h.requestScope(r), r.PathValue("id"), in.Release, in.Expected, r.Header.Get("Idempotency-Key"))
	} else {
		out, e = h.service.Store.Publish(r.Context(), h.requestScope(r), r.PathValue("id"), in.Release, in.Expected, r.Header.Get("Idempotency-Key"))
	}
	reply(w, out, e)
}

type principalKey struct{}

func (h *HTTP) requestScope(r *http.Request) Scope {
	if h.identity == nil {
		return h.scope
	}
	p, _ := r.Context().Value(principalKey{}).(identity.Principal)
	return Scope{Tenant: p.Scope.Tenant, Project: p.Scope.Project}
}
func principal(r *http.Request) identity.Principal {
	p, _ := r.Context().Value(principalKey{}).(identity.Principal)
	return p
}
func (h *HTTP) issueToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Purpose, Resource string
		Seconds           int64
	}
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	if in.Seconds < 1 || in.Seconds > 86400 {
		reply(w, nil, ErrInvalid)
		return
	}
	token, e := h.identity.Issue(r.Context(), principal(r), in.Purpose, in.Resource, time.Duration(in.Seconds)*time.Second)
	if e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, map[string]string{"token": token}, nil)
}
func (h *HTTP) rotateToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token   string
		Seconds int64
	}
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	if in.Seconds < 1 || in.Seconds > 86400 {
		reply(w, nil, ErrInvalid)
		return
	}
	token, e := h.identity.Rotate(r.Context(), principal(r), in.Token, time.Duration(in.Seconds)*time.Second)
	if e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, map[string]string{"token": token}, nil)
}
func (h *HTTP) revokeToken(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token string }
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	if e := h.identity.Revoke(r.Context(), principal(r), in.Token); e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	reply(w, nil, nil)
}
func (h *HTTP) setMember(w http.ResponseWriter, r *http.Request) {
	var in struct{ Subject, Role string }
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	if e := h.identity.SetMember(r.Context(), principal(r), in.Subject, in.Role); e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	reply(w, nil, nil)
}

func (h *HTTP) saveSecret(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID, Name, Value string }
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	reply(w, nil, h.service.SaveSecret(r.Context(), h.requestScope(r), in.ID, in.Name, []byte(in.Value), r.Header.Get("Idempotency-Key")))
}
func (h *HTTP) logs(w http.ResponseWriter, r *http.Request) {
	before := int64(0)
	if r.URL.Query().Has("before") {
		v, e := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		if e != nil || v < 0 {
			reply(w, nil, ErrInvalid)
			return
		}
		before = v
	}
	out, e := h.service.Store.RecordPage(r.Context(), h.requestScope(r), before, r.URL.Query().Get("failures") == "1")
	reply(w, out, e)
}
func (h *HTTP) metrics(w http.ResponseWriter, r *http.Request) {
	out, e := h.service.Store.Records(r.Context(), h.requestScope(r))
	for i := range out {
		out[i].Logs = ""
	}
	reply(w, out, e)
}
func (h *HTTP) secretAudit(w http.ResponseWriter, r *http.Request) {
	out, e := h.service.Store.SecretAudit(r.Context(), h.requestScope(r))
	reply(w, out, e)
}
func (h *HTTP) invoke(w http.ResponseWriter, r *http.Request) {
	var in abi.Request
	if e := decode(w, r, &in); e != nil {
		reply(w, nil, e)
		return
	}
	out, e := h.service.InvokeEndpoint(r.Context(), h.requestScope(r), r.PathValue("id"), in)
	reply(w, out, e)
}

func (h *HTTP) modelMetrics(w http.ResponseWriter, r *http.Request) {
	sc := h.requestScope(r)
	reply(w, h.service.ModelMetrics.Snapshot(time.Now(), sc.Tenant, sc.Project), nil)
}

func (h *HTTP) policyShadow(w http.ResponseWriter, r *http.Request) {
	sc := h.requestScope(r)
	reply(w, h.service.PolicyShadow.Snapshot(time.Now(), sc.Tenant, sc.Project), nil)
}
