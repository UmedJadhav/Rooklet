package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

func (s *Store) CreateRelease(ctx context.Context, sc Scope, r Release, key string) (Release, error) {
	var out Release
	if !validID(r.ID) || !validID(r.Endpoint) || !validID(r.Artifact) || !validID(r.Config) || len(r.Secrets) > 16 || r.ABI != "function-abi-v1" {
		return out, ErrInvalid
	}
	if r.Model != "" && !validID(r.Model) {
		return out, ErrInvalid
	}
	for _, id := range r.Secrets {
		if !validID(id) {
			return out, ErrInvalid
		}
	}
	err := s.mutate(ctx, sc, "release", key, r, func(tx *sql.Tx) (any, error) {
		var kind, state string
		if err := tx.QueryRowContext(ctx, "SELECT digest,kind,state FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, r.Artifact).Scan(&r.Digest, &kind, &state); err != nil {
			return nil, notFound(err)
		}
		if kind != "code" || state != "ready" {
			return nil, ErrConflict
		}
		// GC-marked objects cannot acquire a new release reference.
		var marked int64
		if err := tx.QueryRowContext(ctx, "SELECT gc_after FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, r.Artifact).Scan(&marked); err != nil {
			return nil, err
		}
		if marked != 0 {
			return nil, ErrConflict
		}
		if r.Model != "" {
			if err := tx.QueryRowContext(ctx, "SELECT digest,kind,state,gc_after FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, r.Model).Scan(&r.ModelDigest, &kind, &state, &marked); err != nil {
				return nil, notFound(err)
			}
			if kind != "model" || state != "ready" || marked != 0 {
				return nil, ErrConflict
			}
		} else {
			r.ModelDigest = ""
		}
		if err := tx.QueryRowContext(ctx, "SELECT kind FROM versions WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, r.Config).Scan(&kind); err != nil {
			return nil, notFound(err)
		}
		if kind != "config" {
			return nil, ErrConflict
		}
		for _, id := range r.Secrets {
			if err := tx.QueryRowContext(ctx, "SELECT kind FROM versions WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, id).Scan(&kind); err != nil {
				return nil, notFound(err)
			}
			if kind != "secret" {
				return nil, ErrConflict
			}
		}
		secrets, _ := json.Marshal(r.Secrets)
		_, err := tx.ExecContext(ctx, "INSERT INTO releases(tenant,project,endpoint,id,artifact,digest,abi,config,model,model_digest,secrets) VALUES(?,?,?,?,?,?,?,?,?,?,?)", sc.Tenant, sc.Project, r.Endpoint, r.ID, r.Artifact, r.Digest, r.ABI, r.Config, r.Model, r.ModelDigest, string(secrets))
		return r, err
	}, &out)
	return out, err
}
func scanRelease(row interface{ Scan(...any) error }) (Release, error) {
	var r Release
	var secrets string
	err := row.Scan(&r.ID, &r.Endpoint, &r.Artifact, &r.Digest, &r.ABI, &r.Config, &r.Model, &r.ModelDigest, &secrets)
	if err != nil {
		return r, notFound(err)
	}
	err = json.Unmarshal([]byte(secrets), &r.Secrets)
	return r, err
}

const releaseColumns = "id,endpoint,artifact,digest,abi,config,model,model_digest,secrets"

func (s *Store) Release(ctx context.Context, sc Scope, id string) (Release, error) {
	return scanRelease(s.db.QueryRowContext(ctx, "SELECT "+releaseColumns+" FROM releases WHERE tenant=? AND project=? AND id=? AND deleted=0", sc.Tenant, sc.Project, id))
}

// Publish and Rollback share a CAS transaction. No independently mutable active
// flags exist. Deployment history, audit and outbox are committed with the route.
func (s *Store) Publish(ctx context.Context, sc Scope, endpoint, release string, expected int64, key string) (Event, error) {
	return s.publish(ctx, sc, endpoint, release, expected, key, "publish")
}
func (s *Store) Rollback(ctx context.Context, sc Scope, endpoint, release string, expected int64, key string) (Event, error) {
	return s.publish(ctx, sc, endpoint, release, expected, key, "rollback")
}
func (s *Store) publish(ctx context.Context, sc Scope, endpoint, release string, expected int64, key, reason string) (Event, error) {
	var event Event
	if !validID(endpoint) || !validID(release) || expected < 0 || expected >= 1<<62 {
		return event, ErrInvalid
	}
	err := s.mutate(ctx, sc, reason, key, []any{endpoint, release, expected}, func(tx *sql.Tx) (any, error) {
		var regional int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM regional_policy WHERE tenant=? AND project=? AND endpoint=?", sc.Tenant, sc.Project, endpoint).Scan(&regional); err != nil {
			return nil, err
		}
		if regional > 0 {
			return nil, ErrConflict
		}
		r, err := scanRelease(tx.QueryRowContext(ctx, "SELECT "+releaseColumns+" FROM releases WHERE tenant=? AND project=? AND id=? AND deleted=0", sc.Tenant, sc.Project, release))
		if err != nil {
			return nil, err
		}
		if r.Endpoint != endpoint {
			return nil, ErrConflict
		}
		var state string
		if err = tx.QueryRowContext(ctx, "SELECT state FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, r.Artifact).Scan(&state); err != nil {
			return nil, notFound(err)
		}
		if state != "ready" {
			return nil, ErrConflict
		}
		if r.Model != "" {
			if err = tx.QueryRowContext(ctx, "SELECT state FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, r.Model).Scan(&state); err != nil {
				return nil, notFound(err)
			}
			if state != "ready" {
				return nil, ErrConflict
			}
		}
		if reason == "rollback" {
			var n int
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM deployments WHERE tenant=? AND project=? AND endpoint=? AND release=?", sc.Tenant, sc.Project, endpoint, release).Scan(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, ErrConflict
			}
		}
		err = changed(tx.ExecContext(ctx, "UPDATE endpoints SET previous=active,active=?,generation=generation+1 WHERE tenant=? AND project=? AND id=? AND generation=?", release, sc.Tenant, sc.Project, endpoint, expected))
		if err != nil {
			return nil, err
		}
		args := []any{sc.Tenant, sc.Project, endpoint, expected + 1, release, reason}
		if _, err = tx.ExecContext(ctx, "INSERT INTO deployments VALUES(?,?,?,?,?,?)", args...); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO audit(tenant,project,endpoint,generation,release,reason) VALUES(?,?,?,?,?,?)", args...); err != nil {
			return nil, err
		}
		validUntil := time.Now().Add(RouteTTL).UnixMilli()
		result, err := tx.ExecContext(ctx, "INSERT INTO outbox(tenant,project,endpoint,generation,release,valid_until) VALUES(?,?,?,?,?,?)", append(args[:5:5], validUntil)...)
		if err != nil {
			return nil, err
		}
		id, err := result.LastInsertId()
		return Event{ID: id, Scope: sc, Endpoint: endpoint, Release: release, Generation: expected + 1, ValidUntil: validUntil}, err
	}, &event)
	return event, err
}
func (s *Store) Pending(ctx context.Context, limit int) ([]Event, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,tenant,project,endpoint,generation,release,valid_until FROM outbox WHERE delivered=0 ORDER BY id LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.ID, &e.Scope.Tenant, &e.Scope.Project, &e.Endpoint, &e.Generation, &e.Release, &e.ValidUntil); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

type EventSink interface {
	Apply(context.Context, Event) error
}

// Deliver acknowledges only after sink durability. A crash in between duplicates
// delivery by design; consumers must compare generation atomically.
func (s *Store) Deliver(ctx context.Context, sink EventSink, limit int) error {
	events, err := s.Pending(ctx, limit)
	if err != nil {
		return err
	}
	for _, event := range events {
		if err = sink.Apply(ctx, event); err != nil {
			return err
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE outbox SET delivered=1 WHERE id=?", event.ID); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) DeleteRelease(ctx context.Context, sc Scope, id, key string) error {
	return s.mutate(ctx, sc, "delete-release", key, id, func(tx *sql.Tx) (any, error) {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM regional_rollout WHERE tenant=? AND project=? AND (stable=? OR candidate=?)", sc.Tenant, sc.Project, id, id).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrConflict
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM outbox WHERE tenant=? AND project=? AND release=? AND delivered=0", sc.Tenant, sc.Project, id).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrConflict
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM endpoints WHERE tenant=? AND project=? AND (active=? OR previous=?)", sc.Tenant, sc.Project, id, id).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrConflict
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pins WHERE tenant=? AND project=? AND release=? AND expires>?", sc.Tenant, sc.Project, id, time.Now().UnixMilli()).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrConflict
		}
		return nil, changed(tx.ExecContext(ctx, "UPDATE releases SET deleted=? WHERE tenant=? AND project=? AND id=? AND deleted=0", time.Now().UnixMilli(), sc.Tenant, sc.Project, id))
	}, nil)
}

// Pin prevents release deletion until a bounded invocation has definitely ended.
// Callers must finish before ttl; lost processes conservatively retain until expiry.
func (s *Store) Pin(ctx context.Context, sc Scope, id, pin string, ttl time.Duration) (Release, error) {
	if !validID(pin) || ttl <= 0 || ttl > time.Minute {
		return Release{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Release{}, err
	}
	defer tx.Rollback()
	r, err := scanRelease(tx.QueryRowContext(ctx, "SELECT "+releaseColumns+" FROM releases WHERE tenant=? AND project=? AND id=? AND deleted=0", sc.Tenant, sc.Project, id))
	if err != nil {
		return r, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO pins VALUES(?,?,?,?,?)", sc.Tenant, sc.Project, id, pin, time.Now().Add(ttl).UnixMilli())
	if err != nil {
		return r, err
	}
	return r, tx.Commit()
}
func (s *Store) Unpin(ctx context.Context, sc Scope, pin string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM pins WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, pin)
	return err
}

// Collect preserves the initial upload/deployment window before marking orphaned
// ready artifacts. Marked artifacts cannot acquire references. It waits one
// retention interval, then rechecks
// in the deleting transaction. Tombstone metadata is kept to explain old API keys.
func (s *Service) Collect(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		return ErrInvalid
	}
	tx, err := s.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	_, err = tx.ExecContext(ctx, "DELETE FROM pins WHERE expires<=?", now)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT tenant,project,`+artifactColumns+` FROM artifacts a WHERE state='ready' AND (gc_after>0 OR expires<=?) AND NOT EXISTS(SELECT 1 FROM releases r WHERE r.tenant=a.tenant AND r.project=a.project AND (r.artifact=a.id OR r.model=a.id) AND (r.deleted=0 OR r.deleted>?)) ORDER BY id LIMIT ?`, now, now-Retention.Milliseconds(), limit)
	if err != nil {
		return err
	}
	type item struct {
		sc Scope
		a  Artifact
	}
	var items []item
	for rows.Next() {
		var x item
		if err = rows.Scan(&x.sc.Tenant, &x.sc.Project, &x.a.ID, &x.a.Digest, &x.a.Size, &x.a.Kind, &x.a.State, &x.a.Expires, &x.a.Lease, &x.a.Fence, &x.a.Failure, &x.a.GCAfter); err != nil {
			rows.Close()
			return err
		}
		items = append(items, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, x := range items {
		if x.a.GCAfter == 0 {
			_, err = tx.ExecContext(ctx, "UPDATE artifacts SET gc_after=? WHERE tenant=? AND project=? AND id=?", now+Retention.Milliseconds(), x.sc.Tenant, x.sc.Project, x.a.ID)
		} else if x.a.GCAfter <= now {
			_, err = tx.ExecContext(ctx, "UPDATE artifacts SET state='deleting' WHERE tenant=? AND project=? AND id=?", x.sc.Tenant, x.sc.Project, x.a.ID)
		}
		if err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.Reconcile(ctx, limit)
}
