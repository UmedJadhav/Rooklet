// Package identity binds verified provider subjects and opaque credentials to
// durable tenant authority. Caller-supplied tenant IDs are selectors, not proof.
package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"time"

	_ "modernc.org/sqlite"
)

var ErrDenied = errors.New("access_denied")
var ErrLimit = errors.New("rate_limited")
var identifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

type Scope struct{ Tenant, Project string }
type Principal struct {
	Subject                 string
	Scope                   Scope
	Purpose, Resource, Role string
	Epoch                   int64
	Expires                 int64
	TenantAdmin             bool
}
type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
	abs, e := filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	u := url.URL{Scheme: "file", Path: abs}
	db, e := sql.Open("sqlite", u.String()+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate")
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	tx, e := db.BeginTx(context.Background(), nil)
	if e != nil {
		db.Close()
		return nil, e
	}
	defer tx.Rollback()
	_, e = tx.Exec("CREATE TABLE IF NOT EXISTS identity_schema(version INTEGER NOT NULL)")
	if e != nil {
		db.Close()
		return nil, e
	}
	var version int
	e = tx.QueryRow("SELECT version FROM identity_schema").Scan(&version)
	if e == sql.ErrNoRows {
		_, e = tx.Exec("INSERT INTO identity_schema VALUES(0)")
	}
	if e != nil || version > 4 {
		db.Close()
		return nil, errors.New("unsupported identity schema")
	}
	if version == 0 {
		_, e = tx.Exec(`CREATE TABLE IF NOT EXISTS tenants(id TEXT PRIMARY KEY, disabled INTEGER NOT NULL DEFAULT 0, epoch INTEGER NOT NULL DEFAULT 1);
 CREATE TABLE IF NOT EXISTS members(tenant TEXT NOT NULL REFERENCES tenants(id), subject TEXT NOT NULL, role TEXT NOT NULL CHECK(role IN ('owner','developer','viewer')), PRIMARY KEY(tenant,subject));
 CREATE TABLE IF NOT EXISTS tokens(hash TEXT PRIMARY KEY, tenant TEXT NOT NULL REFERENCES tenants(id), project TEXT NOT NULL, subject TEXT NOT NULL, purpose TEXT NOT NULL, resource TEXT NOT NULL, expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS rates(tenant TEXT NOT NULL, bucket TEXT NOT NULL, window INTEGER NOT NULL, used INTEGER NOT NULL, PRIMARY KEY(tenant,bucket));
 CREATE TABLE IF NOT EXISTS audit(id INTEGER PRIMARY KEY, tenant TEXT NOT NULL, subject TEXT NOT NULL, action TEXT NOT NULL, at INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS provider_binding(id INTEGER PRIMARY KEY CHECK(id=1), issuer TEXT NOT NULL);
 UPDATE identity_schema SET version=1;`)
	}
	if e == nil && version < 2 {
		_, e = tx.Exec(`CREATE INDEX IF NOT EXISTS token_tenant ON tokens(tenant);
 CREATE TRIGGER IF NOT EXISTS member_quota BEFORE INSERT ON members WHEN NOT EXISTS(SELECT 1 FROM members WHERE tenant=NEW.tenant AND subject=NEW.subject) AND (SELECT count(*) FROM members WHERE tenant=NEW.tenant)>=100 BEGIN SELECT RAISE(ABORT,'member_quota'); END;
 CREATE TRIGGER IF NOT EXISTS audit_retention AFTER INSERT ON audit BEGIN DELETE FROM audit WHERE tenant=NEW.tenant AND (at<NEW.at-2592000000 OR id NOT IN (SELECT id FROM audit WHERE tenant=NEW.tenant ORDER BY id DESC LIMIT 10000)); END;
 UPDATE identity_schema SET version=2;`)
	}
	if e == nil && version < 3 {
		_, e = tx.Exec("ALTER TABLE tenants ADD COLUMN removal_done INTEGER NOT NULL DEFAULT 0; UPDATE identity_schema SET version=3;")
	}
	if e == nil && version < 4 {
		_, e = tx.Exec("CREATE TABLE maintenance(key TEXT PRIMARY KEY,value TEXT NOT NULL); UPDATE identity_schema SET version=4;")
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		db.Close()
		return nil, e
	}
	return &Store{db}, nil
}
func (s *Store) Close() error { return s.db.Close() }

// Bootstrap is an offline administrator boundary, never an unauthenticated API.
func (s *Store) Bootstrap(ctx context.Context, tenant, subject string) error {
	if !identifier.MatchString(tenant) || subject == "" || len(subject) > 512 {
		return ErrDenied
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "INSERT INTO tenants(id) VALUES(?)", tenant); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO members VALUES(?,?,'owner')", tenant, subject); e != nil {
		return e
	}
	return tx.Commit()
}
func member(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, subject string, scope Scope) (Principal, error) {
	p := Principal{Subject: subject, Scope: scope, Purpose: "management", TenantAdmin: true}
	if !identifier.MatchString(scope.Tenant) || !identifier.MatchString(scope.Project) {
		return p, ErrDenied
	}
	e := q.QueryRowContext(ctx, "SELECT m.role,t.epoch FROM members m JOIN tenants t ON t.id=m.tenant WHERE m.tenant=? AND m.subject=? AND t.disabled=0", scope.Tenant, subject).Scan(&p.Role, &p.Epoch)
	if e != nil {
		return Principal{}, ErrDenied
	}
	return p, nil
}
func (s *Store) Member(ctx context.Context, subject string, scope Scope) (Principal, error) {
	return member(ctx, s.db, subject, scope)
}
func (p Principal) Allows(action string) bool {
	if p.Purpose != "management" {
		return false
	}
	switch action {
	case "read":
		return p.Role == "viewer" || p.Role == "developer" || p.Role == "owner"
	case "write":
		return p.Role == "developer" || p.Role == "owner"
	case "admin":
		return p.Role == "owner" && p.TenantAdmin
	}
	return false
}
func (s *Store) SetMember(ctx context.Context, actor Principal, subject, role string) error {
	if subject == "" || len(subject) > 512 || (role != "owner" && role != "developer" && role != "viewer") {
		return ErrDenied
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	p, e := member(ctx, tx, actor.Subject, actor.Scope)
	if e != nil || actor.Purpose != "management" || !actor.TenantAdmin || !p.Allows("admin") {
		return ErrDenied
	}
	// Preserve at least one owner; membership removal is equivalent to revoking
	// all that subject's tokens because authentication joins membership each time.
	if subject == actor.Subject && role != "owner" {
		return ErrDenied
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO members VALUES(?,?,?) ON CONFLICT(tenant,subject) DO UPDATE SET role=excluded.role", p.Scope.Tenant, subject, role); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO audit(tenant,subject,action,at) VALUES(?,?,?,?)", p.Scope.Tenant, p.Subject, "membership_set", time.Now().UnixMilli()); e != nil {
		return e
	}
	return tx.Commit()
}
func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func (s *Store) Issue(ctx context.Context, actor Principal, purpose, resource string, ttl time.Duration) (string, error) {
	return s.issue(ctx, actor, purpose, resource, ttl, "")
}
func (s *Store) issue(ctx context.Context, actor Principal, purpose, resource string, ttl time.Duration, previous string) (string, error) {
	if (purpose == "artifact" && ttl > time.Minute) || ttl <= 0 || ttl > 24*time.Hour || (purpose != "management" && purpose != "invocation" && purpose != "artifact") || ((purpose == "invocation" || purpose == "artifact") && !identifier.MatchString(resource)) || (purpose == "management" && resource != "") {
		return "", ErrDenied
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	p, e := member(ctx, tx, actor.Subject, actor.Scope)
	if e != nil || actor.Purpose != "management" || !p.Allows("write") {
		return "", ErrDenied
	}
	if previous != "" {
		r, e := tx.ExecContext(ctx, "UPDATE tokens SET revoked=1 WHERE hash=? AND tenant=? AND project=? AND subject=? AND purpose=? AND resource=? AND revoked=0 AND expires>?", hash(previous), p.Scope.Tenant, p.Scope.Project, p.Subject, purpose, resource, time.Now().UnixMilli())
		if e != nil {
			return "", e
		}
		n, _ := r.RowsAffected()
		if n != 1 {
			return "", ErrDenied
		}
	}
	if previous != "" {
		if _, e = tx.ExecContext(ctx, "DELETE FROM tokens WHERE hash=?", hash(previous)); e != nil {
			return "", e
		}
	}
	if _, e = tx.ExecContext(ctx, "DELETE FROM tokens WHERE tenant=? AND (expires<=? OR revoked=1)", p.Scope.Tenant, time.Now().UnixMilli()); e != nil {
		return "", e
	}
	var count int
	if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM tokens WHERE tenant=?", p.Scope.Tenant).Scan(&count); e != nil {
		return "", e
	}
	if count >= 100 {
		return "", ErrLimit
	}
	token := "rk_" + rand.Text() + rand.Text()
	_, e = tx.ExecContext(ctx, "INSERT INTO tokens(hash,tenant,project,subject,purpose,resource,expires) VALUES(?,?,?,?,?,?,?)", hash(token), p.Scope.Tenant, p.Scope.Project, p.Subject, purpose, resource, time.Now().Add(ttl).UnixMilli())
	if e != nil {
		return "", e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO audit(tenant,subject,action,at) VALUES(?,?,?,?)", p.Scope.Tenant, p.Subject, "token_issue", time.Now().UnixMilli()); e != nil {
		return "", e
	}
	if e = tx.Commit(); e != nil {
		return "", e
	}
	return token, nil
}
func (s *Store) Rotate(ctx context.Context, actor Principal, previous string, ttl time.Duration) (string, error) {
	p, e := s.Authenticate(ctx, previous)
	if e != nil || p.Subject != actor.Subject || p.Scope != actor.Scope {
		return "", ErrDenied
	}
	return s.issue(ctx, actor, p.Purpose, p.Resource, ttl, previous)
}
func (s *Store) Authenticate(ctx context.Context, token string) (Principal, error) {
	var p Principal
	if len(token) < 32 || len(token) > 256 {
		return p, ErrDenied
	}
	e := s.db.QueryRowContext(ctx, `SELECT k.tenant,k.project,k.subject,k.purpose,k.resource,m.role,t.epoch,k.expires FROM tokens k JOIN tenants t ON t.id=k.tenant JOIN members m ON m.tenant=k.tenant AND m.subject=k.subject WHERE k.hash=? AND k.revoked=0 AND k.expires>? AND t.disabled=0`, hash(token), time.Now().UnixMilli()).Scan(&p.Scope.Tenant, &p.Scope.Project, &p.Subject, &p.Purpose, &p.Resource, &p.Role, &p.Epoch, &p.Expires)
	if e != nil {
		return Principal{}, ErrDenied
	}
	return p, nil
}
func (s *Store) Revoke(ctx context.Context, actor Principal, token string) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	p, e := member(ctx, tx, actor.Subject, actor.Scope)
	if e != nil || actor.Purpose != "management" || !p.Allows("write") {
		return ErrDenied
	}
	r, e := tx.ExecContext(ctx, "UPDATE tokens SET revoked=1 WHERE hash=? AND tenant=? AND project=? AND (subject=? OR ?='owner')", hash(token), p.Scope.Tenant, p.Scope.Project, p.Subject, p.Role)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n != 1 {
		return ErrDenied
	}
	return tx.Commit()
}

// Disable revokes all existing credentials before executor retirement/data cleanup.
func (s *Store) Disable(ctx context.Context, actor Principal) error { return s.disable(ctx, actor, 2) }
func (s *Store) Suspend(ctx context.Context, actor Principal) error { return s.disable(ctx, actor, 1) }
func (s *Store) disable(ctx context.Context, actor Principal, state int) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	p, e := member(ctx, tx, actor.Subject, actor.Scope)
	if e != nil || actor.Purpose != "management" || !actor.TenantAdmin || !p.Allows("admin") {
		return ErrDenied
	}
	if _, e = tx.ExecContext(ctx, "UPDATE tenants SET disabled=?,epoch=epoch+1,removal_done=0 WHERE id=?", state, p.Scope.Tenant); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO audit(tenant,subject,action,at) VALUES(?,?,?,?)", p.Scope.Tenant, p.Subject, "tenant_disabled", time.Now().UnixMilli()); e != nil {
		return e
	}
	return tx.Commit()
}

// Admit uses a durable fixed window. Restart never resets a tenant's allowance.
// Buckets are host-selected constants, not caller input.
func (s *Store) Admit(ctx context.Context, p Principal, bucket string, limit int) error {
	if (bucket != "management" && bucket != "invocation" && bucket != "snapshot") || limit < 1 {
		return ErrDenied
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	current, e := member(ctx, tx, p.Subject, p.Scope)
	if e != nil || current.Epoch != p.Epoch {
		return ErrDenied
	}
	window := time.Now().Unix() / 60
	_, e = tx.ExecContext(ctx, `INSERT INTO rates VALUES(?,?,?,1) ON CONFLICT(tenant,bucket) DO UPDATE SET window=excluded.window,used=CASE WHEN rates.window=excluded.window THEN rates.used+1 ELSE 1 END WHERE rates.window<>excluded.window OR rates.used<?`, p.Scope.Tenant, bucket, window, limit)
	if e != nil {
		return e
	}
	var changed int
	if e = tx.QueryRowContext(ctx, "SELECT changes()").Scan(&changed); e != nil {
		return e
	}
	if changed != 1 {
		return ErrLimit
	}
	return tx.Commit()
}

// BindIssuer prevents an operator's provider reconfiguration from reusing a
// subject from another issuer. Migrating identity providers requires an explicit
// membership migration, never silently changing a URL at process restart.
func (s *Store) BindIssuer(ctx context.Context, issuer string) error {
	u, e := url.Parse(issuer)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		return ErrDenied
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "INSERT INTO provider_binding VALUES(1,?) ON CONFLICT DO NOTHING", issuer); e != nil {
		return e
	}
	var bound string
	if e = tx.QueryRowContext(ctx, "SELECT issuer FROM provider_binding WHERE id=1").Scan(&bound); e != nil {
		return e
	}
	if bound != issuer {
		return ErrDenied
	}
	return tx.Commit()
}

func (s *Store) DisabledTenants(ctx context.Context) ([]string, error) {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "INSERT INTO maintenance VALUES('removal_cursor','') ON CONFLICT DO NOTHING"); e != nil {
		return nil, e
	}
	var after string
	if e = tx.QueryRowContext(ctx, "SELECT value FROM maintenance WHERE key='removal_cursor'").Scan(&after); e != nil {
		return nil, e
	}
	out := []string{}
	for attempt := 0; attempt < 2; attempt++ {
		rows, e := tx.QueryContext(ctx, "SELECT id FROM tenants WHERE disabled=2 AND removal_done=0 AND id>? ORDER BY id LIMIT 100", after)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return nil, e
			}
			out = append(out, id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
		if len(out) > 0 {
			after = out[len(out)-1]
			break
		}
		after = ""
	}
	if _, e = tx.ExecContext(ctx, "UPDATE maintenance SET value=? WHERE key='removal_cursor'", after); e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return out, nil
}
func (s *Store) Prune(ctx context.Context) error {
	_, e := s.db.ExecContext(ctx, "DELETE FROM tokens WHERE expires<=? OR revoked=1 OR tenant IN (SELECT id FROM tenants WHERE disabled<>0); DELETE FROM members WHERE tenant IN (SELECT id FROM tenants WHERE disabled=2); DELETE FROM audit WHERE at<?", time.Now().UnixMilli(), time.Now().Add(-30*24*time.Hour).UnixMilli())
	return e
}

func (s *Store) RemovalDone(ctx context.Context, tenant string) error {
	_, e := s.db.ExecContext(ctx, "UPDATE tenants SET removal_done=1 WHERE id=? AND disabled=2", tenant)
	return e
}
