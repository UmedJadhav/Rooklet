package control

import (
	"context"
	"errors"
	"net/http"
	"rooklet.local/rooklet/internal/identity"
	"time"
)

func (h *HTTP) deleteTenant(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.Allows("admin") {
		reply(w, nil, ErrNotFound)
		return
	}
	// Durable identity disable is the removal intent across the two databases.
	// Maintenance retries even if the process dies before metadata gets its marker.
	if e := h.identity.Disable(r.Context(), p); e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	e := h.service.RemoveTenant(r.Context(), p.Scope.Tenant)
	reply(w, map[string]string{"status": "removal_started"}, e)
}
func (s *Service) RemoveTenant(ctx context.Context, tenant string) error {
	if e := s.Store.Usage.Remove(ctx, tenant); e != nil {
		return e
	}
	if !validID(tenant) {
		return ErrInvalid
	}
	// Clear at committed removal intent, including when Revoke later fails.
	// This is the same gate used by execution-record fencing + model observation;
	// no per-tenant in-memory tombstones or executor I/O are retained under it.
	s.telemetryMu.Lock()
	intentCtx, finishIntent := context.WithTimeout(ctx, time.Second)
	_, e := s.Store.db.ExecContext(intentCtx, "INSERT INTO tenant_removals VALUES(?,?,'pending') ON CONFLICT DO NOTHING", tenant, time.Now().UnixMilli())
	finishIntent()
	if e == nil {
		s.ModelMetrics.RemoveTenant(tenant)
		s.PolicyShadow.RemoveTenant(tenant)
	}
	s.telemetryMu.Unlock()
	if e != nil {
		return e
	}
	if s.Executor != nil {
		if e = s.Executor.Revoke(tenant); e != nil {
			return e
		}
	}
	select {
	case s.regionalIO <- struct{}{}:
		defer func() { <-s.regionalIO }()
	case <-ctx.Done():
		return ctx.Err()
	}
	// Fence every in-flight publisher/upload/validator before deleting bytes.
	tx, e := s.Store.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "UPDATE artifacts SET state='deleting',fence=fence+1,lease=0 WHERE tenant=? AND state<>'deleted'; UPDATE endpoints SET active='',previous='',generation=generation+1 WHERE tenant=? AND active<>''; DELETE FROM pins WHERE tenant=?", tenant, tenant, tenant); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	rows, e := s.Store.db.QueryContext(ctx, "SELECT project,"+artifactColumns+" FROM artifacts WHERE tenant=? AND state='deleting' LIMIT 100", tenant)
	if e != nil {
		return e
	}
	type item struct {
		project string
		a       Artifact
	}
	var batch []item
	for rows.Next() {
		var it item
		if e = rows.Scan(&it.project, &it.a.ID, &it.a.Digest, &it.a.Size, &it.a.Kind, &it.a.State, &it.a.Expires, &it.a.Lease, &it.a.Fence, &it.a.Failure, &it.a.GCAfter); e != nil {
			rows.Close()
			return e
		}
		batch = append(batch, it)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, it := range batch {
		for _, region := range s.Regions {
			if e = region.Objects.Delete(ctx, objectKey(Scope{tenant, it.project}, it.a)); e != nil {
				return e
			}
		}
		if e = s.Objects.Delete(ctx, objectKey(Scope{tenant, it.project}, it.a)); e != nil {
			return e
		}
		if _, e = s.Store.db.ExecContext(ctx, "UPDATE artifacts SET state='deleted' WHERE tenant=? AND project=? AND id=?", tenant, it.project, it.a.ID); e != nil {
			return e
		}
	}
	var remaining int
	if e = s.Store.db.QueryRowContext(ctx, "SELECT count(*) FROM artifacts WHERE tenant=? AND state<>'deleted'", tenant).Scan(&remaining); e != nil {
		return e
	}
	if remaining > 0 {
		return nil
	}
	tx, e = s.Store.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	// Remove payload/config/secret and product metadata in foreign-key order.
	// Only the pseudonymous removal marker and finite audit remain afterward.
	for _, table := range []string{"regional_failures", "regional_readiness", "regional_rollout", "regional_policy", "execution_records", "pins", "outbox", "audit", "idempotency", "deployments", "releases", "versions", "artifacts", "endpoints", "projects"} {
		if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE tenant=?", tenant); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, "UPDATE tenant_removals SET status='removed' WHERE tenant=?", tenant); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Service) SecurityMaintenance(ctx context.Context, authority *identity.Store) error {
	tenants, e := authority.DisabledTenants(ctx)
	if e != nil {
		return e
	}
	var result error
	for _, tenant := range tenants {
		if e = s.RemoveTenant(ctx, tenant); e != nil {
			result = errors.Join(result, e)
			continue
		}
		var status string
		if e = s.Store.db.QueryRowContext(ctx, "SELECT status FROM tenant_removals WHERE tenant=?", tenant).Scan(&status); e != nil {
			result = errors.Join(result, e)
			continue
		}
		if status == "removed" {
			result = errors.Join(result, authority.RemovalDone(ctx, tenant))
		}
	}
	result = errors.Join(result, s.Store.Usage.Flush(ctx), s.removeProjects(ctx))
	result = errors.Join(result, authority.Prune(ctx), s.Store.PruneSecurityRecords(ctx))
	return result
}
func (h *HTTP) emergency(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.Allows("admin") {
		reply(w, nil, ErrNotFound)
		return
	}
	if e := h.identity.Suspend(r.Context(), p); e != nil {
		reply(w, nil, ErrNotFound)
		return
	}
	if h.service.Executor != nil {
		if e := h.service.Executor.Revoke(p.Scope.Tenant); e != nil {
			reply(w, nil, e)
			return
		}
	}
	reply(w, map[string]string{"status": "suspended"}, nil)
}
