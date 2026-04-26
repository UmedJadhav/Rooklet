package control

import (
	"net/http"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/remote"
	"strings"
	"time"
)

// runtimeSnapshot is available only to a scoped invocation token AND a verified
// cluster certificate. It exports one immutable release and short-lived security
// grant, never arbitrary tenant/config/secret selection from caller headers.
func (h *HTTP) runtimeSnapshot(w http.ResponseWriter, r *http.Request) {
	p, ok := r.Context().Value(principalKey{}).(identity.Principal)
	if !ok || p.Purpose != "invocation" || p.Resource != r.PathValue("id") || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		reply(w, nil, ErrNotFound)
		return
	}
	sc := h.requestScope(r)
	ep, e := h.service.Store.Endpoint(r.Context(), sc, p.Resource)
	if e != nil {
		reply(w, nil, e)
		return
	}
	residency, policyErr := h.service.Store.Residency(r.Context(), sc, ep.ID)
	region := r.URL.Query().Get("region")
	if policyErr != nil && policyErr != ErrNotFound {
		reply(w, nil, policyErr)
		return
	}
	if policyErr == nil && !residency.allows(region) || policyErr == ErrNotFound && region != "" {
		reply(w, nil, ErrInvalid)
		return
	}
	var candidate string
	var percent int
	if region != "" {
		if r.Header.Get("X-Rooklet-Runtime") != remote.RegionalProfile {
			reply(w, nil, ErrInvalid)
			return
		}
		// One SQL snapshot ties the entire routing plan to a single generation.
		e = h.service.Store.db.QueryRowContext(r.Context(), "SELECT e.active,e.generation,o.candidate,o.percent FROM endpoints e JOIN regional_rollout o ON o.tenant=e.tenant AND o.project=e.project AND o.endpoint=e.id WHERE e.tenant=? AND e.project=? AND e.id=?", sc.Tenant, sc.Project, ep.ID).Scan(&ep.Active, &ep.Generation, &candidate, &percent)
		if e != nil {
			reply(w, nil, e)
			return
		}
	}
	now := time.Now()
	until := now.Add(remote.SecurityTTL)
	principal := principal(r)
	if principal.Expires > 0 && time.UnixMilli(principal.Expires).Before(until) {
		until = time.UnixMilli(principal.Expires)
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	build := func(id string) (remote.Snapshot, error) {
		release, err := h.service.Store.Release(r.Context(), sc, id)
		if err != nil {
			return remote.Snapshot{}, err
		}
		var data []byte
		if region == "" {
			data, err = h.service.ReadArtifact(r.Context(), sc, release.Artifact)
		} else {
			backend, ok := h.service.Regions[region]
			if !ok {
				return remote.Snapshot{}, ErrBusy
			}
			var a Artifact
			a, err = h.service.Store.Artifact(r.Context(), sc, release.Artifact)
			if err == nil {
				data, err = backend.Objects.Get(r.Context(), objectKey(sc, a))
			}
		}
		if err != nil {
			return remote.Snapshot{}, err
		}
		env, err := h.service.environment(r.Context(), sc, release)
		if err != nil {
			return remote.Snapshot{}, err
		}
		return remote.Snapshot{Home: residency.Home, Failover: residency.Failover, Tenant: sc.Tenant, Project: sc.Project, Endpoint: ep.ID, Release: release.ID, Digest: release.Digest, CredentialHash: remote.CredentialHash(token), Generation: uint64(ep.Generation), RouteUntil: now.Add(remote.RouteTTL).UnixNano(), SecurityUntil: until.UnixNano(), Wasm: data, Environment: env}, nil
	}
	snapshot, err := build(ep.Active)
	if err != nil {
		reply(w, nil, err)
		return
	}
	if region != "" {
		if candidate != "" {
			c, e := build(candidate)
			if e != nil {
				reply(w, nil, e)
				return
			}
			snapshot.Candidate = &c
			snapshot.Percent = percent
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, snapshot, nil)
}

// runtimeEvent reads a single coalesced outbox hint. Missing/pruned events are
// harmless because consumers also fetch full authoritative snapshots on a timer.
func (h *HTTP) runtimeEvent(w http.ResponseWriter, r *http.Request) {
	p, ok := r.Context().Value(principalKey{}).(identity.Principal)
	if !ok || p.Purpose != "invocation" || p.Resource != r.PathValue("id") || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		reply(w, nil, ErrNotFound)
		return
	}
	sc := h.requestScope(r)
	var generation uint64
	e := h.service.Store.db.QueryRowContext(r.Context(), "SELECT coalesce(max(generation),0) FROM outbox WHERE tenant=? AND project=? AND endpoint=?", sc.Tenant, sc.Project, p.Resource).Scan(&generation)
	w.Header().Set("Cache-Control", "no-store")
	reply(w, struct{ Generation uint64 }{generation}, e)
}
