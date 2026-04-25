package control

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/remote"
)

// CheckRegionalRollouts is a control-authority maintenance task. Three consecutive
// failed synthetic checks stop a canary and CAS rollback to its retained stable
// release. Customer reports and the learned shadow policy cannot actuate it.
func (s *Service) CheckRegionalRollouts(ctx context.Context) error {
	rows, err := s.Store.db.QueryContext(ctx, "SELECT o.tenant,o.project,o.endpoint,o.stable,o.candidate,e.generation FROM regional_rollout o JOIN endpoints e ON e.tenant=o.tenant AND e.project=o.project AND e.id=o.endpoint WHERE o.candidate<>'' ORDER BY o.tenant,o.project,o.endpoint LIMIT 10")
	if err != nil {
		return err
	}
	type rollout struct {
		sc                          Scope
		endpoint, stable, candidate string
		generation                  int64
	}
	var all []rollout
	for rows.Next() {
		var x rollout
		if err = rows.Scan(&x.sc.Tenant, &x.sc.Project, &x.endpoint, &x.stable, &x.candidate, &x.generation); err != nil {
			rows.Close()
			return err
		}
		all = append(all, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	s.transitioned("regional-observed")
	for _, x := range all {
		p, e := s.Store.Residency(ctx, x.sc, x.endpoint)
		if e != nil {
			return e
		}
		r, e := s.Store.Release(ctx, x.sc, x.candidate)
		if e != nil {
			return e
		}
		failed := false
		for _, name := range []string{p.Home, p.Failover} {
			if name == "" {
				continue
			}
			backend := s.Regions[name]
			if backend.Objects == nil || backend.Probe == nil {
				failed = true
				break
			}
			a, e := s.Store.Artifact(ctx, x.sc, r.Artifact)
			if e != nil {
				return e
			}
			read, cancelRead := context.WithTimeout(ctx, time.Second)
			data, e := backend.Objects.Get(read, objectKey(x.sc, a))
			cancelRead()
			if e != nil {
				failed = true
				break
			}
			environment, cancelEnvironment := context.WithTimeout(ctx, time.Second)
			env, e := s.environment(environment, x.sc, r)
			cancelEnvironment()
			if e != nil {
				failed = true
				break
			}
			call, cancel := context.WithTimeout(ctx, executor.InvocationLimit)
			e = backend.Probe(call, remote.Probe{Tenant: x.sc.Tenant, Project: x.sc.Project, Endpoint: x.endpoint, Digest: r.Digest, Wasm: data, Environment: env, Request: abi.Request{Method: "GET", EscapedPath: "/"}})
			cancel()
			if e != nil {
				failed = true
				break
			}
		}
		n := 0
		if failed {
			n = 1
		}
		_, e = s.Store.db.ExecContext(ctx, `INSERT INTO regional_failures SELECT ?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM tenant_removals WHERE tenant=?) AND EXISTS(SELECT 1 FROM endpoints WHERE tenant=? AND project=? AND id=? AND generation=?)
   ON CONFLICT(tenant,project,endpoint) DO UPDATE SET generation=excluded.generation,consecutive=CASE WHEN excluded.consecutive=0 THEN 0 WHEN regional_failures.generation=excluded.generation THEN regional_failures.consecutive+1 ELSE 1 END`, x.sc.Tenant, x.sc.Project, x.endpoint, x.generation, n, x.sc.Tenant, x.sc.Tenant, x.sc.Project, x.endpoint, x.generation)
		if e != nil {
			return e
		}
		if e = s.Store.db.QueryRowContext(ctx, "SELECT consecutive FROM regional_failures WHERE tenant=? AND project=? AND endpoint=? AND generation=?", x.sc.Tenant, x.sc.Project, x.endpoint, x.generation).Scan(&n); e != nil {
			if e == sql.ErrNoRows {
				continue
			}
			return e
		}
		if n >= 3 {
			_, e = s.Store.ShiftRegion(ctx, x.sc, x.endpoint, x.stable, 100, x.generation, true, fmt.Sprintf("automatic-%d", x.generation))
			if e != nil && e != ErrConflict {
				return e
			}
		}
	}
	return nil
}
