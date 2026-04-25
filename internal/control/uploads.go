package control

import (
	"context"
	"errors"
	"io"
	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/model"
	"rooklet.local/rooklet/internal/prewarm"
	"rooklet.local/rooklet/internal/secrets"
	"rooklet.local/rooklet/internal/validator"
	"sync"
	"sync/atomic"
	"time"
)

type Objects interface {
	Put(context.Context, string, io.Reader, int64) error
	Get(context.Context, string) ([]byte, error)
	Delete(context.Context, string) error
}
type Validator interface {
	Validate(context.Context, []byte) error
}

// Service has finite admission. The transport must also bound accepted connections
// and upload body reads; context cannot forcibly interrupt an arbitrary io.Reader.
type Service struct {
	ObserveExecutionFailure func(ExecutionFailure)
	lastExecutionFailure    atomic.Int64
	regionalIO              chan struct{}     // serializes bounded replica writes with tenant removal
	Regions                 map[string]Region // immutable startup configuration, at most two regions
	// telemetryMu linearizes durable removal intent + aggregate clearing with
	// execution-record fencing + aggregate observation. Never hold it across
	// executor/revoke I/O; nested Monitor locking always follows this gate.
	telemetryMu         sync.Mutex
	ModelMetrics        model.Monitor
	PolicyShadow        *prewarm.Monitor
	ExecutorMemoryLimit int64
	Executor            TenantExecutor
	Keys                secrets.Service
	Store               *Store
	Objects             Objects
	Validator           Validator
	slots               chan struct{}
	afterTransition     func(string)
}

func NewService(s *Store, objects Objects, validator Validator) *Service {
	return &Service{regionalIO: make(chan struct{}, 1), PolicyShadow: prewarm.NewMonitor(), Store: s, Objects: objects, Validator: validator, slots: make(chan struct{}, 4)}
}
func (s *Service) admit() bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
		return false
	}
}
func (s *Service) release() { <-s.slots }
func (s *Service) transitioned(state string) {
	if s.afterTransition != nil {
		s.afterTransition(state)
	}
}
func (s *Store) claim(ctx context.Context, sc Scope, id, from, to string) (Artifact, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Artifact{}, err
	}
	defer tx.Rollback()
	a, err := scanArtifact(tx.QueryRowContext(ctx, "SELECT "+artifactColumns+" FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, id))
	if err != nil {
		return a, err
	}
	now := time.Now().UnixMilli()
	if a.State != from || a.Expires <= now {
		return a, ErrConflict
	}
	a.State = to
	a.Fence++
	a.Lease = time.Now().Add(OperationTTL).UnixMilli()
	_, err = tx.ExecContext(ctx, "UPDATE artifacts SET state=?,fence=?,lease=? WHERE tenant=? AND project=? AND id=?", to, a.Fence, a.Lease, sc.Tenant, sc.Project, id)
	if err != nil {
		return a, err
	}
	return a, tx.Commit()
}
func (s *Store) finish(ctx context.Context, sc Scope, a Artifact, state, failure string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE artifacts SET state=?,failure=?,lease=0 WHERE tenant=? AND project=? AND id=? AND fence=? AND state=? AND lease>? AND expires>?", state, failure, sc.Tenant, sc.Project, a.ID, a.Fence, a.State, time.Now().UnixMilli(), time.Now().UnixMilli()))
}
func (s *Service) Upload(ctx context.Context, sc Scope, id string, reader io.Reader) error {
	if !s.admit() {
		return ErrBusy
	}
	defer s.release()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	a, err := s.Store.Artifact(ctx, sc, id)
	if err != nil {
		return err
	}
	if a.State == "uploaded" || a.State == "validating" || a.State == "ready" {
		return nil
	}
	a, err = s.Store.claim(ctx, sc, id, "allocated", "uploading")
	if err != nil {
		return err
	}
	// Metadata allocation precedes every object write. A crash after PUT leaves a
	// discoverable key, so reconciliation does not depend on a storage event/list.
	if err = s.Objects.Put(ctx, objectKey(sc, a), reader, a.Size); err != nil {
		return err
	}
	s.transitioned("object-committed")
	err = s.Store.finish(ctx, sc, a, "uploaded", "")
	if err == nil {
		s.transitioned("uploaded")
	}
	return err
}
func (s *Service) Finalize(ctx context.Context, sc Scope, id string) error {
	if !s.admit() {
		return ErrBusy
	}
	defer s.release()
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	a, err := s.Store.Artifact(ctx, sc, id)
	if err != nil {
		return err
	}
	if a.State == "ready" {
		return nil
	}
	if a.State == "failed" {
		return ErrInvalidArtifact
	}
	a, err = s.Store.claim(ctx, sc, id, "uploaded", "validating")
	if err != nil {
		return err
	}
	s.transitioned("validating")
	data, err := s.Objects.Get(ctx, objectKey(sc, a))
	if err != nil {
		return err
	}
	if int64(len(data)) != a.Size {
		return ErrInvalidArtifact
	}
	if a.Kind == "code" {
		if s.Validator == nil {
			return ErrBusy
		}
		err = s.Validator.Validate(ctx, data)
	}
	// Retry infrastructure failures by leaving a leased validating row. Policy
	// rejection is terminal; the caller must allocate a new immutable upload.
	if err != nil {
		if errors.Is(err, validator.ErrRejected) || errors.Is(err, validator.ErrBudget) {
			if e := s.Store.finish(ctx, sc, a, "failed", "artifact_invalid"); e != nil {
				return e
			}
			return ErrInvalidArtifact
		}
		return err
	}
	err = s.Store.finish(ctx, sc, a, "ready", "")
	if err == nil {
		s.transitioned("ready")
	}
	return err
}

// ReadArtifact checks ownership/state before contacting storage, even for a digest
// already present for another tenant. Clients cannot use object keys as authority.
func (s *Service) ReadArtifact(ctx context.Context, sc Scope, id string) ([]byte, error) {
	a, err := s.Store.Artifact(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	if a.State != "ready" {
		return nil, ErrConflict
	}
	data, err := s.Objects.Get(ctx, objectKey(sc, a))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != a.Size {
		return nil, ErrInvalidArtifact
	}
	return data, nil
}

// Reconcile is a bounded restart-safe scan. Expired operation leases are fenced
// before recovery. It never treats an incomplete or absent object as validated.
func (s *Service) Reconcile(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		return ErrInvalid
	}
	if !s.admit() {
		return ErrBusy
	}
	defer s.release()
	rows, err := s.Store.db.QueryContext(ctx, "SELECT tenant,project,"+artifactColumns+" FROM artifacts WHERE (state IN ('uploading','validating','failed','deleting') OR (state IN ('allocated','uploaded') AND expires<=?)) AND lease<=? ORDER BY expires,id LIMIT ?", time.Now().UnixMilli(), time.Now().UnixMilli(), limit)
	if err != nil {
		return err
	}
	type record struct {
		sc Scope
		a  Artifact
	}
	var records []record
	for rows.Next() {
		var r record
		if err = rows.Scan(&r.sc.Tenant, &r.sc.Project, &r.a.ID, &r.a.Digest, &r.a.Size, &r.a.Kind, &r.a.State, &r.a.Expires, &r.a.Lease, &r.a.Fence, &r.a.Failure, &r.a.GCAfter); err != nil {
			rows.Close()
			return err
		}
		records = append(records, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, r := range records {
		a := r.a
		sc := r.sc
		if a.State == "deleting" || a.State == "failed" || a.State == "expired" || a.Expires <= time.Now().UnixMilli() {
			// Terminal metadata remains durable until object deletion succeeds. Fencing
			// precedes deletion so a late validator cannot promote the object.
			result, e := s.Store.db.ExecContext(ctx, "UPDATE artifacts SET state='deleting',fence=fence+1 WHERE tenant=? AND project=? AND id=? AND fence=? AND state=? AND lease<=?", sc.Tenant, sc.Project, a.ID, a.Fence, a.State, time.Now().UnixMilli())
			if e = changed(result, e); errors.Is(e, ErrConflict) {
				continue
			} else if e != nil {
				return e
			}
			for _, region := range s.Regions {
				if e = region.Objects.Delete(ctx, objectKey(sc, a)); e != nil {
					return e
				}
			}
			if e = s.Objects.Delete(ctx, objectKey(sc, a)); e != nil {
				return e
			}
			if _, e = s.Store.db.ExecContext(ctx, "UPDATE artifacts SET state='deleted',lease=0 WHERE tenant=? AND project=? AND id=? AND state='deleting'", sc.Tenant, sc.Project, a.ID); e != nil {
				return e
			}
			continue
		}
		if a.State == "allocated" {
			continue
		}
		// Claim recovery exclusively. A concurrently running stale operation cannot
		// finish after this fence changes, and every physical blob is immutable.
		result, e := s.Store.db.ExecContext(ctx, "UPDATE artifacts SET fence=fence+1,lease=? WHERE tenant=? AND project=? AND id=? AND fence=? AND lease<=?", time.Now().Add(OperationTTL).UnixMilli(), sc.Tenant, sc.Project, a.ID, a.Fence, time.Now().UnixMilli())
		if e = changed(result, e); errors.Is(e, ErrConflict) {
			continue
		} else if e != nil {
			return e
		}
		a.Fence++
		a.Lease = time.Now().Add(OperationTTL).UnixMilli()
		data, e := s.Objects.Get(ctx, objectKey(sc, a))
		state := "uploaded"
		if errors.Is(e, blob.ErrMissing) {
			state = "allocated"
		} else if e != nil {
			return e
		} else if int64(len(data)) != a.Size {
			state = "failed"
		}
		if e = s.Store.finish(ctx, sc, a, state, ""); e != nil && !errors.Is(e, ErrConflict) {
			return e
		}
	}
	return nil
}
