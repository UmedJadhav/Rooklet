package control

import (
	"context"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/invocation"
	"rooklet.local/rooklet/internal/model"
	"rooklet.local/rooklet/internal/prewarm"
	"rooklet.local/rooklet/internal/usage"
	"time"
)

type previewUsageKey struct{}

type TenantExecutor interface {
	Invoke(context.Context, string, executor.Request) (executor.Response, executor.Measurement, error)
	Revoke(string) error
}

func (s *Service) execute(ctx context.Context, sc Scope, r Release, request abi.Request) (response abi.Response, resultErr error) {
	var removed int
	if e := s.Store.db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM tenant_removals WHERE tenant=?)+(SELECT count(*) FROM project_removals WHERE tenant=? AND project=?)", sc.Tenant, sc.Tenant, sc.Project).Scan(&removed); e != nil {
		return abi.Response{}, e
	}
	if removed > 0 {
		return abi.Response{}, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, executor.InvocationLimit)
	defer cancel()
	stage := "executor_missing"
	var measurement executor.Measurement
	defer func() {
		if resultErr != nil {
			s.executionFailure(stage, resultErr, measurement)
		}
	}()
	if s.Executor == nil {
		return abi.Response{}, ErrBusy
	}
	stage = "artifact_fetch"
	data, e := s.ReadArtifact(ctx, sc, r.Artifact)
	if e != nil {
		return abi.Response{}, e
	}
	stage = "environment"
	env, e := s.environment(ctx, sc, r)
	if e != nil {
		return abi.Response{}, e
	}
	stage = "invocation_id"
	id, e := invocation.NewID()
	if e != nil {
		return abi.Response{}, e
	}
	deadline, _ := ctx.Deadline()
	request.Metadata = abi.Metadata{InvocationID: id, DeadlineUnixMilli: deadline.UnixMilli()}
	stage = "request_encode"
	if _, e = abi.EncodeRequest(request); e != nil {
		return abi.Response{}, ErrInvalid
	}
	preview, _ := ctx.Value(previewUsageKey{}).(bool)
	meta := usage.Meta{Tenant: sc.Tenant, Project: sc.Project, Endpoint: r.Endpoint, Release: r.ID, Invocation: id, Attempt: id, Region: "local", MemoryBytes: s.ExecutorMemoryLimit, Preview: preview}
	if e = s.Store.Usage.Reserve(ctx, meta); e != nil {
		return abi.Response{}, ErrBusy
	}
	if e = s.Store.Usage.Start(ctx, meta); e != nil {
		return abi.Response{}, ErrBusy
	}
	defer func() {
		cleanup, finish := context.WithTimeout(context.Background(), time.Second)
		defer finish()
		phase := "outcome_unknown"
		if resultErr == nil {
			phase = "succeeded"
			if preview {
				phase = "preview"
			}
		}
		if err := s.Store.Usage.Transition(cleanup, id, phase); err != nil {
			if resultErr == nil {
				resultErr = err
			}
			return
		}
		// Ledger outage keeps source outbox intact for maintenance replay.
		_ = s.Store.Usage.Flush(cleanup)
	}()
	if e = s.Store.Usage.Transition(ctx, id, "started"); e != nil {
		return abi.Response{}, e
	}
	start := time.Now()
	stage = "executor"
	var out executor.Response
	out, measurement, e = s.Executor.Invoke(ctx, sc.Tenant, executor.Request{Wasm: data, Request: request, Environment: env})

	code := "succeeded"
	if e != nil {
		code = "executor_failed"
	} else if out.Error != "" {
		code = out.Error
	}
	// The existing durable tenant_removals row is the tombstone. One local
	// ownership gate makes its write/clear atomic relative to the conditional
	// execution record and subsequent volatile observation. A separate DB check
	// followed by Observe would still allow deletion between those operations.
	auditErr := func() error {
		s.telemetryMu.Lock()
		defer s.telemetryMu.Unlock()
		cleanup, finish := context.WithTimeout(context.Background(), time.Second)
		defer finish()
		inserted, err := s.Store.db.ExecContext(cleanup, "INSERT INTO execution_records(tenant,project,id,code,micros,logs,at) SELECT ?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM tenant_removals WHERE tenant=?) AND NOT EXISTS(SELECT 1 FROM project_removals WHERE tenant=? AND project=?)", sc.Tenant, sc.Project, id, code, time.Since(start).Microseconds(), out.Logs, time.Now().UnixMilli(), sc.Tenant, sc.Tenant, sc.Project)
		if err != nil {
			return err
		}
		n, err := inserted.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		s.PolicyShadow.Observe(prewarm.Key{Tenant: sc.Tenant, Project: sc.Project, Artifact: r.Artifact}, prewarm.Observation{Start: start, End: time.Now(), ArtifactBytes: int64(len(data)), CompileNanos: out.CompileNanos, ColdNanos: time.Since(start).Nanoseconds(), MemoryCurrent: measurement.MemoryCurrent, MemoryLimit: s.ExecutorMemoryLimit, CacheHit: out.CacheHit, Success: e == nil && out.Error == ""})
		if r.Model != "" {
			// Recompute only aggregate counters from this bounded numeric contract. Never
			// retain request features, entity IDs, labels, or untrusted guest metric tags.
			if b, err := model.Load([]byte(env["APP_MODEL_BUNDLE"]), r.ModelDigest); err == nil {
				var input model.Input
				valid := model.StrictJSON(request.Body, model.MaxInputBytes, &input) == nil
				s.ModelMetrics.Observe(time.Now(), model.MetricKey{Tenant: sc.Tenant, Project: sc.Project, Digest: r.ModelDigest}, b, input, valid && e == nil && out.Error == "" && out.Response.Status == 200)
			}
		}
		return nil
	}()
	if auditErr == ErrNotFound {
		stage = "audit"
		return abi.Response{}, ErrNotFound
	}

	if e != nil {
		return abi.Response{}, e
	}
	if auditErr != nil {
		stage = "audit"
		return abi.Response{}, auditErr
	}
	if out.Error != "" {
		stage = "executor_guest"
		return abi.Response{}, &invocation.Error{Code: invocation.Code(out.Error)}
	}
	stage = "response_encode"
	b, e := abi.EncodeResponse(out.Response)
	if e != nil {
		return abi.Response{}, ErrInvalidArtifact
	}
	return abi.DecodeResponse(b)
}
func (s *Service) InvokeEndpoint(ctx context.Context, sc Scope, endpoint string, request abi.Request) (response abi.Response, resultErr error) {
	stage := "residency"
	defer func() {
		if resultErr != nil && stage != "" {
			s.executionFailure(stage, resultErr, executor.Measurement{})
		}
	}()
	if _, err := s.Store.Residency(ctx, sc, endpoint); err == nil {
		return abi.Response{}, ErrConflict
	} else if err != ErrNotFound {
		return abi.Response{}, err
	}
	stage = "endpoint_lookup"
	ep, e := s.Store.Endpoint(ctx, sc, endpoint)
	if e != nil {
		return abi.Response{}, e
	}
	if ep.Active == "" {
		return abi.Response{}, ErrNotFound
	}
	stage = "pin_id"
	pin, e := invocation.NewID()
	if e != nil {
		return abi.Response{}, e
	}
	stage = "release_pin"
	r, e := s.Store.Pin(ctx, sc, ep.Active, pin, time.Minute)
	if e != nil {
		return abi.Response{}, e
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Store.Unpin(cleanup, sc, pin)
	}()
	stage = ""
	return s.execute(ctx, sc, r, request)
}

type Record struct {
	ID, Code     string
	Sequence, At int64
	Micros       int64
	Logs         string
}

func (s *Store) Records(ctx context.Context, sc Scope) ([]Record, error) {
	return s.RecordPage(ctx, sc, 0, false)
}
func (s *Store) retention() time.Duration {
	if s.LogRetention > 0 && s.LogRetention <= 24*time.Hour {
		return s.LogRetention
	}
	return 24 * time.Hour
}
func (s *Store) RecordPage(ctx context.Context, sc Scope, before int64, failures bool) ([]Record, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT id,code,micros,logs,sequence,at FROM execution_records WHERE tenant=? AND project=? AND at>? AND (?=0 OR sequence<?) AND (?=0 OR code<>'succeeded') ORDER BY sequence DESC LIMIT 100", sc.Tenant, sc.Project, time.Now().Add(-s.retention()).UnixMilli(), before, before, failures)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		var r Record
		var log []byte
		if e = rows.Scan(&r.ID, &r.Code, &r.Micros, &log, &r.Sequence, &r.At); e != nil {
			return nil, e
		}
		r.Logs = string(log)
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Store) PruneSecurityRecords(ctx context.Context) error {
	_, e := s.db.ExecContext(ctx, "DELETE FROM secret_audit WHERE at<?; DELETE FROM execution_records WHERE at<?", time.Now().Add(-30*24*time.Hour).UnixMilli(), time.Now().Add(-s.retention()).UnixMilli())
	return e
}
