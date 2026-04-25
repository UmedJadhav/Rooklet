// Package control owns durable metadata. Scope is supplied by an authenticated
// transport, never taken from an untrusted tenant header. Phase 6 adds identity.
package control

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"modernc.org/sqlite"
	"rooklet.local/rooklet/internal/usage"
)

var (
	ErrNotFound        = errors.New("not_found")
	ErrConflict        = errors.New("conflict")
	ErrInvalid         = errors.New("invalid_request")
	ErrBusy            = errors.New("capacity_unavailable")
	ErrInvalidArtifact = errors.New("artifact_invalid")
)

type Scope struct{ Tenant, Project string }
type Artifact struct {
	ID, Digest, Kind, State, Failure     string
	Size, Expires, Lease, Fence, GCAfter int64
}
type Release struct {
	ID, Endpoint, Artifact, Digest, ABI, Config, Model, ModelDigest string
	Secrets                                                         []string
}
type Endpoint struct {
	ID, Active, Previous string
	Generation           int64
}
type Event struct {
	ID                int64
	Scope             Scope
	Endpoint, Release string
	Generation        int64
	ValidUntil        int64
}
type Store struct {
	db           *sql.DB
	Usage        *usage.Store
	LogRetention time.Duration
}

//go:embed migrations/*.sql
var migrations embed.FS

// Open uses WAL and FULL fsync durability; files must live on reliable local disk.
// SQLite is the single-host implementation, not a replicated managed database.
func Open(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs}
	db, err := sql.Open("sqlite", u.String()+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err = s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	s.Usage, err = usage.Init(db)
	if err == nil {
		err = s.Usage.Recover(context.Background())
	}
	if err == nil {
		err = s.Usage.Flush(context.Background())
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS schema_version(version INTEGER NOT NULL)"); err != nil {
		return err
	}
	var v int
	err = tx.QueryRowContext(ctx, "SELECT version FROM schema_version").Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, "INSERT INTO schema_version VALUES(0)")
	}
	if err != nil {
		return err
	}
	if v > 7 {
		return errors.New("metadata schema is newer than this binary")
	}
	for next := v + 1; next <= 7; next++ {
		b, e := migrations.ReadFile(fmt.Sprintf("migrations/%03d.sql", next))
		if e != nil {
			return e
		}
		// Commit eba0392 briefly added the column to schema002; accept that
		// intermediate learner checkout as well as the original committed v2.
		present := 0
		if next == 3 {
			if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('outbox') WHERE name='valid_until'").Scan(&present); e != nil {
				return e
			}
		}
		if present == 0 {
			if _, e = tx.ExecContext(ctx, string(b)); e != nil {
				return e
			}
		}
		if _, e = tx.ExecContext(ctx, "UPDATE schema_version SET version=?", next); e != nil {
			return e
		}
	}
	return tx.Commit()
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

func validID(id string) bool   { return idPattern.MatchString(id) }
func validScope(sc Scope) bool { return validID(sc.Tenant) && validID(sc.Project) }
func validDigest(d string) bool {
	b, e := hex.DecodeString(d)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == d
}
func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
func changed(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

// BootstrapTenant is an administrator-only provisioning boundary.
func (s *Store) BootstrapTenant(ctx context.Context, tenant string) error {
	if !validID(tenant) {
		return ErrInvalid
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO tenants VALUES(?) ON CONFLICT DO NOTHING", tenant)
	return err
}

// mutate stores the request fingerprint and reply atomically with the effect.
// Keys are retained with metadata; reusing one for different input is a conflict.
func (s *Store) mutate(ctx context.Context, sc Scope, op, key string, input any, fn func(*sql.Tx) (any, error), out any) error {
	if !validScope(sc) || !validID(key) {
		return ErrInvalid
	}
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(data))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var deleting int
	if err = tx.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM tenant_removals WHERE tenant=?)+(SELECT count(*) FROM project_removals WHERE tenant=? AND project=?)", sc.Tenant, sc.Tenant, sc.Project).Scan(&deleting); err != nil {
		return err
	}
	if deleting > 0 {
		return ErrNotFound
	}
	var prior string
	var result []byte
	err = tx.QueryRowContext(ctx, "SELECT fingerprint,result FROM idempotency WHERE tenant=? AND project=? AND operation=? AND key=?", sc.Tenant, sc.Project, op, key).Scan(&prior, &result)
	if err == nil {
		if prior != fingerprint {
			return ErrConflict
		}
		if out != nil {
			return json.Unmarshal(result, out)
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	value, err := fn(tx)
	if err != nil {
		var constraint *sqlite.Error
		if errors.As(err, &constraint) && constraint.Code()&255 == 19 {
			if strings.Contains(err.Error(), "tenant_quota") {
				return ErrBusy
			}
			return ErrConflict
		}
		return err
	}
	result, err = json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO idempotency VALUES(?,?,?,?,?,?)", sc.Tenant, sc.Project, op, key, fingerprint, result)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(result, out)
	}
	return nil
}
func (s *Store) CreateProject(ctx context.Context, sc Scope, key string) error {
	return s.mutate(ctx, sc, "project", key, sc, func(tx *sql.Tx) (any, error) {
		_, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?)", sc.Tenant, sc.Project)
		return nil, err
	}, nil)
}
func (s *Store) CreateEndpoint(ctx context.Context, sc Scope, id, key string) error {
	if !validID(id) {
		return ErrInvalid
	}
	return s.mutate(ctx, sc, "endpoint", key, id, func(tx *sql.Tx) (any, error) {
		_, err := tx.ExecContext(ctx, "INSERT INTO endpoints(tenant,project,id) VALUES(?,?,?)", sc.Tenant, sc.Project, id)
		return nil, err
	}, nil)
}
func (s *Store) CreateVersion(ctx context.Context, sc Scope, id, kind, value, key string) error {
	if !validID(id) || (kind != "config" && kind != "secret") || len(value) > 65536 {
		return ErrInvalid
	}
	return s.mutate(ctx, sc, "version", key, []string{id, kind, value}, func(tx *sql.Tx) (any, error) {
		_, err := tx.ExecContext(ctx, "INSERT INTO versions VALUES(?,?,?,?,?)", sc.Tenant, sc.Project, id, kind, value)
		return nil, err
	}, nil)
}
func (s *Store) Endpoint(ctx context.Context, sc Scope, id string) (Endpoint, error) {
	var e Endpoint
	e.ID = id
	err := s.db.QueryRowContext(ctx, "SELECT generation,active,previous FROM endpoints WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, id).Scan(&e.Generation, &e.Active, &e.Previous)
	return e, notFound(err)
}
func (s *Store) ListEndpoints(ctx context.Context, sc Scope, after string, limit int) ([]Endpoint, error) {
	if limit < 1 || limit > 100 || !validScope(sc) {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,generation,active,previous FROM endpoints WHERE tenant=? AND project=? AND id>? ORDER BY id LIMIT ?", sc.Tenant, sc.Project, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Endpoint{}
	for rows.Next() {
		var e Endpoint
		if err = rows.Scan(&e.ID, &e.Generation, &e.Active, &e.Previous); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

const UploadTTL = 15 * time.Minute
const OperationTTL = 45 * time.Second
const Retention = 24 * time.Hour
const MaxArtifactBytes int64 = 10 << 20

func (s *Store) Allocate(ctx context.Context, sc Scope, id, digest, kind string, size int64, key string) (Artifact, error) {
	var out Artifact
	if !validID(id) || !validDigest(digest) || size < 1 || size > MaxArtifactBytes || (kind != "code" && kind != "model") {
		return out, ErrInvalid
	}
	err := s.mutate(ctx, sc, "allocate", key, []any{id, digest, kind, size}, func(tx *sql.Tx) (any, error) {
		var total int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM artifacts WHERE tenant=?", sc.Tenant).Scan(&total); err != nil {
			return nil, err
		}
		if total >= 1000 {
			return nil, ErrBusy
		}
		var n int
		var reserved int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*),coalesce(sum(size),0) FROM artifacts WHERE tenant=? AND state NOT IN ('deleted','expired')", sc.Tenant).Scan(&n, &reserved); err != nil {
			return nil, err
		}
		if n >= 100 || reserved+size > 100<<20 {
			return nil, ErrBusy
		}
		a := Artifact{ID: id, Digest: digest, Kind: kind, Size: size, State: "allocated", Expires: time.Now().Add(UploadTTL).UnixMilli()}
		_, err := tx.ExecContext(ctx, "INSERT INTO artifacts(tenant,project,id,digest,size,kind,state,expires) VALUES(?,?,?,?,?,?,?,?)", sc.Tenant, sc.Project, id, digest, size, kind, a.State, a.Expires)
		return a, err
	}, &out)
	return out, err
}
func scanArtifact(row interface{ Scan(...any) error }) (Artifact, error) {
	var a Artifact
	err := row.Scan(&a.ID, &a.Digest, &a.Size, &a.Kind, &a.State, &a.Expires, &a.Lease, &a.Fence, &a.Failure, &a.GCAfter)
	return a, notFound(err)
}

const artifactColumns = "id,digest,size,kind,state,expires,lease,fence,failure,gc_after"

func (s *Store) Artifact(ctx context.Context, sc Scope, id string) (Artifact, error) {
	return scanArtifact(s.db.QueryRowContext(ctx, "SELECT "+artifactColumns+" FROM artifacts WHERE tenant=? AND project=? AND id=?", sc.Tenant, sc.Project, id))
}
func objectKey(sc Scope, a Artifact) string {
	return sc.Tenant + "/" + sc.Project + "/" + a.ID + "/" + a.Digest
}
