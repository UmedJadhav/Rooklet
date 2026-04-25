package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/remote"
)

// Region is trusted startup configuration, not customer supplied readiness.
// Probe must execute in the target region and check live capacity/runtime there.
type Region struct {
	Objects Objects
	Probe   func(context.Context, remote.Probe) error
}
type Residency struct{ Home, Failover string }
type RegionalStatus struct {
	Accepted               bool
	Region, State, Failure string
	ReadyUntil             int64
	RoutingGeneration      int64
	Stable, Candidate      string
	Percent                int
}

const ReadinessTTL = 60 * time.Second

func (s *Store) Residency(ctx context.Context, sc Scope, endpoint string) (Residency, error) {
	var p Residency
	err := s.db.QueryRowContext(ctx, "SELECT home,failover FROM regional_policy WHERE tenant=? AND project=? AND endpoint=?", sc.Tenant, sc.Project, endpoint).Scan(&p.Home, &p.Failover)
	return p, notFound(err)
}
func (s *Service) ConfigureResidency(ctx context.Context, sc Scope, endpoint string, p Residency, key string) error {
	if !validID(endpoint) || !validID(p.Home) || s.Regions[p.Home].Objects == nil || p.Failover == p.Home || (p.Failover != "" && (!validID(p.Failover) || s.Regions[p.Failover].Objects == nil)) {
		return ErrInvalid
	}
	return s.Store.mutate(ctx, sc, "residency", key, []any{endpoint, p}, func(tx *sql.Tx) (any, error) {
		var generation int64
		if err := tx.QueryRowContext(ctx, "SELECT generation FROM endpoints WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, endpoint).Scan(&generation); err != nil {
			return nil, notFound(err)
		}
		if generation != 0 {
			return nil, ErrConflict
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO regional_policy VALUES(?,?,?,?,?)", sc.Tenant, sc.Project, endpoint, p.Home, p.Failover)
		return p, err
	}, nil)
}
func (p Residency) allows(region string) bool {
	return region == p.Home || (p.Failover != "" && region == p.Failover)
}

// PrepareRegion copies and reads back immutable code/model objects before the
// isolated validation and target worker probe. One bounded pin protects GC.
// Readiness never changes the active route; a failed/restarted prepare is safe.
func (s *Service) PrepareRegion(ctx context.Context, sc Scope, id, region string) error {
	backend, ok := s.Regions[region]
	if !ok || backend.Objects == nil || backend.Probe == nil {
		return ErrInvalid
	}
	if !s.admit() {
		return ErrBusy
	}
	defer s.release()
	select {
	case s.regionalIO <- struct{}{}:
		defer func() { <-s.regionalIO }()
	default:
		return ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	pin := fmt.Sprintf("region-%d", time.Now().UnixNano())
	r, err := s.Store.Pin(ctx, sc, id, pin, time.Minute)
	if err != nil {
		return err
	}
	defer func() {
		c, end := context.WithTimeout(context.Background(), time.Second)
		defer end()
		_ = s.Store.Unpin(c, sc, pin)
	}()
	p, err := s.Store.Residency(ctx, sc, r.Endpoint)
	if err != nil {
		return err
	}
	if !p.allows(region) {
		return ErrInvalid
	}
	// Fenced by mutate's durable tenant-removal check at both boundaries.
	mark := func(state, failure string, expires int64) error {
		return s.Store.mutate(ctx, sc, "region-ready", pin+"-"+state, []any{id, region, state}, func(tx *sql.Tx) (any, error) {
			_, e := tx.ExecContext(ctx, "INSERT INTO regional_readiness VALUES(?,?,?,?,?,?,?) ON CONFLICT(tenant,project,release,region) DO UPDATE SET state=excluded.state,expires=excluded.expires,failure=excluded.failure", sc.Tenant, sc.Project, id, region, state, expires, failure)
			return nil, e
		}, nil)
	}
	if err = mark("preparing", "", 0); err != nil {
		return err
	}
	var code []byte
	for _, artifact := range []string{r.Artifact, r.Model} {
		if artifact == "" {
			continue
		}
		a, e := s.Store.Artifact(ctx, sc, artifact)
		if e != nil {
			err = e
			break
		}
		data, e := s.ReadArtifact(ctx, sc, artifact)
		if e != nil {
			err = e
			break
		}
		if e = backend.Objects.Put(ctx, objectKey(sc, a), bytes.NewReader(data), int64(len(data))); e != nil {
			err = e
			break
		}
		copy, e := backend.Objects.Get(ctx, objectKey(sc, a))
		if e != nil {
			err = e
			break
		}
		if int64(len(copy)) != a.Size || fmt.Sprintf("%x", sha256.Sum256(copy)) != a.Digest {
			err = ErrInvalidArtifact
			break
		}
		if artifact == r.Artifact {
			code = copy
		}
	}
	if err == nil {
		err = s.Validator.Validate(ctx, code)
	}
	if err == nil {
		var env map[string]string
		env, err = s.environment(ctx, sc, r)
		if err == nil {
			err = backend.Probe(ctx, remote.Probe{Tenant: sc.Tenant, Project: sc.Project, Endpoint: r.Endpoint, Digest: r.Digest, Wasm: code, Environment: env, Request: abi.Request{Method: "GET", EscapedPath: "/"}})
		}
	}
	if err != nil {
		_ = mark("failed", "replication_validation_capacity_or_probe_failed", 0)
		return err
	}
	return mark("ready", "", time.Now().Add(ReadinessTTL).UnixMilli())
}

// ShiftRegion changes one authoritative generation for all allowed regions.
// Both releases must be ready everywhere that can receive traffic. Rollback is
// a new generation and bypasses gradual increments, never a decrement or replay.
func (s *Store) ShiftRegion(ctx context.Context, sc Scope, endpoint, release string, percent int, expected int64, rollback bool, key string) (Event, error) {
	var out Event
	if !validID(endpoint) || !validID(release) || percent < 0 || percent > 100 || expected < 0 || expected >= 1<<62 {
		return out, ErrInvalid
	}
	err := s.mutate(ctx, sc, "regional-shift", key, []any{endpoint, release, percent, expected, rollback}, func(tx *sql.Tx) (any, error) {
		var home, failover, active, previous string
		var generation int64
		e := tx.QueryRowContext(ctx, "SELECT p.home,p.failover,e.active,e.previous,e.generation FROM regional_policy p JOIN endpoints e ON e.tenant=p.tenant AND e.project=p.project AND e.id=p.endpoint WHERE p.tenant=? AND p.project=? AND p.endpoint=?", sc.Tenant, sc.Project, endpoint).Scan(&home, &failover, &active, &previous, &generation)
		if e != nil {
			return nil, notFound(e)
		}
		if generation != expected {
			return nil, ErrConflict
		}
		r, e := scanRelease(tx.QueryRowContext(ctx, "SELECT "+releaseColumns+" FROM releases WHERE tenant=? AND project=? AND id=? AND deleted=0", sc.Tenant, sc.Project, release))
		if e != nil {
			return nil, e
		}
		if r.Endpoint != endpoint {
			return nil, ErrConflict
		}
		var stable, candidate string
		var current int
		e = tx.QueryRowContext(ctx, "SELECT stable,candidate,percent FROM regional_rollout WHERE tenant=? AND project=? AND endpoint=?", sc.Tenant, sc.Project, endpoint).Scan(&stable, &candidate, &current)
		if e != nil && e != sql.ErrNoRows {
			return nil, e
		}
		if active == "" {
			if percent != 100 || rollback {
				return nil, ErrConflict
			}
			stable = release
			candidate = ""
			current = 100
		} else if rollback {
			if release != stable && release != previous {
				return nil, ErrConflict
			}
			stable = release
			candidate = ""
			current = 100
		} else {
			if release == stable || (candidate != "" && candidate != release) || percent <= current && candidate != "" || percent == 0 || percent > 25 && candidate == "" || candidate != "" && percent-current > 25 {
				return nil, ErrConflict
			}
			if candidate == "" {
				var activeCanaries int
				if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM regional_rollout WHERE candidate<>''").Scan(&activeCanaries); e != nil {
					return nil, e
				}
				if activeCanaries >= 10 {
					return nil, ErrBusy
				}
			}
			candidate = release
			current = percent
		}
		// Promotion checks are transactionally adjacent to the route mutation.
		for _, id := range []string{stable, candidate} {
			if id == "" {
				continue
			}
			for _, region := range []string{home, failover} {
				if region == "" {
					continue
				}
				var n int
				if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM regional_readiness WHERE tenant=? AND project=? AND release=? AND region=? AND state='ready' AND (expires>? OR ?)", sc.Tenant, sc.Project, id, region, time.Now().UnixMilli(), rollback).Scan(&n); e != nil {
					return nil, e
				}
				if n != 1 {
					return nil, ErrConflict
				}
			}
		}
		if candidate != "" && current == 100 {
			previous = stable
			stable = candidate
			candidate = ""
		} else if rollback {
			previous = active
		}
		if e = changed(tx.ExecContext(ctx, "UPDATE endpoints SET active=?,previous=?,generation=generation+1 WHERE tenant=? AND project=? AND id=? AND generation=?", stable, previous, sc.Tenant, sc.Project, endpoint, expected)); e != nil {
			return nil, e
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO regional_rollout VALUES(?,?,?,?,?,?) ON CONFLICT(tenant,project,endpoint) DO UPDATE SET stable=excluded.stable,candidate=excluded.candidate,percent=excluded.percent", sc.Tenant, sc.Project, endpoint, stable, candidate, current)
		if e != nil {
			return nil, e
		}
		reason := "regional-promotion"
		if rollback {
			reason = "regional-rollback"
		}
		args := []any{sc.Tenant, sc.Project, endpoint, expected + 1, release, reason}
		if _, e = tx.ExecContext(ctx, "INSERT INTO deployments VALUES(?,?,?,?,?,?)", args...); e != nil {
			return nil, e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO audit(tenant,project,endpoint,generation,release,reason) VALUES(?,?,?,?,?,?)", args...); e != nil {
			return nil, e
		}
		until := time.Now().Add(RouteTTL).UnixMilli()
		result, e := tx.ExecContext(ctx, "INSERT INTO outbox(tenant,project,endpoint,generation,release,valid_until) VALUES(?,?,?,?,?,?)", sc.Tenant, sc.Project, endpoint, expected+1, stable, until)
		if e != nil {
			return nil, e
		}
		id, e := result.LastInsertId()
		return Event{ID: id, Scope: sc, Endpoint: endpoint, Release: stable, Generation: expected + 1, ValidUntil: until}, e
	}, &out)
	return out, err
}
func (s *Store) RegionalStatus(ctx context.Context, sc Scope, id string) ([]RegionalStatus, error) {
	r, err := s.Release(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	p, err := s.Residency(ctx, sc, r.Endpoint)
	if err != nil {
		return nil, err
	}
	var out []RegionalStatus
	for _, region := range []string{p.Home, p.Failover} {
		if region == "" {
			continue
		}
		x := RegionalStatus{Accepted: true, Region: region, State: "accepted"}
		err = s.db.QueryRowContext(ctx, "SELECT state,expires,failure FROM regional_readiness WHERE tenant=? AND project=? AND release=? AND region=?", sc.Tenant, sc.Project, id, region).Scan(&x.State, &x.ReadyUntil, &x.Failure)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if x.State == "ready" && x.ReadyUntil <= time.Now().UnixMilli() {
			x.State = "readiness_expired"
		}
		ep, e := s.Endpoint(ctx, sc, r.Endpoint)
		if e != nil {
			return nil, e
		}
		x.RoutingGeneration = ep.Generation
		err = s.db.QueryRowContext(ctx, "SELECT stable,candidate,percent FROM regional_rollout WHERE tenant=? AND project=? AND endpoint=?", sc.Tenant, sc.Project, r.Endpoint).Scan(&x.Stable, &x.Candidate, &x.Percent)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}
