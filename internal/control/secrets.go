package control

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/model"
	"rooklet.local/rooklet/internal/secrets"
	"strings"
	"time"
)

var approvedName = regexp.MustCompile(`^(APP|SECRET)_[A-Z][A-Z0-9_]{0,47}$`)

type secretRecord struct {
	Name         string
	KeyReference string
	Ciphertext   []byte
}

// SaveSecret creates a new immutable encrypted version. KMS context binds the
// ciphertext to the exact tenant/project/version/name, preventing copy attacks.
func (s *Service) SaveSecret(ctx context.Context, sc Scope, id, name string, plain []byte, key string) error {
	if !validScope(sc) || !validID(id) || !validID(key) || !approvedName.MatchString(name) || !strings.HasPrefix(name, "SECRET_") || len(plain) < 1 || len(plain) > 4096 || s.Keys == nil {
		return ErrInvalid
	}
	if e := s.Store.BindKey(ctx, s.Keys.Reference()); e != nil {
		return e
	}
	binding := secrets.Binding{Tenant: sc.Tenant, Project: sc.Project, Version: id, Name: name}
	if e := s.Store.secretAudit(ctx, sc, id, "encrypt_attempt"); e != nil {
		return e
	}
	encrypted, e := s.Keys.Encrypt(ctx, binding, plain)
	if e != nil {
		_ = s.Store.secretAudit(ctx, sc, id, "encrypt_denied")
		return e
	}
	value, e := json.Marshal(secretRecord{Name: name, Ciphertext: encrypted, KeyReference: s.Keys.Reference()})
	if e != nil {
		return e
	}
	// Avoid persisting plaintext even in idempotency fingerprints/results. Version
	// immutability makes repeated same-ID writes conflict; rotation uses a new ID.
	if e = s.Store.CreateVersion(ctx, sc, id, "secret", string(value), key); e != nil {
		return e
	}
	return s.Store.secretAudit(ctx, sc, id, "encrypt_stored")
}
func (s *Store) secretAudit(ctx context.Context, sc Scope, version, action string) error {
	p, _ := ctx.Value(principalKey{}).(identity.Principal)
	correlation, _ := ctx.Value(correlationKey{}).(string)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	result, e := s.db.ExecContext(cleanup, "INSERT INTO secret_audit(tenant,project,version,action,at,subject,correlation) SELECT ?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM tenant_removals WHERE tenant=?) AND EXISTS(SELECT 1 FROM projects WHERE tenant=? AND id=?)", sc.Tenant, sc.Project, version, action, time.Now().UnixMilli(), p.Subject, correlation, sc.Tenant, sc.Tenant, sc.Project)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}
func (s *Service) environment(ctx context.Context, sc Scope, r Release) (map[string]string, error) {
	environment := map[string]string{}
	var value string
	e := s.Store.db.QueryRowContext(ctx, "SELECT value FROM versions WHERE tenant=? AND project=? AND id=? AND kind='config'", sc.Tenant, sc.Project, r.Config).Scan(&value)
	if e != nil {
		return nil, notFound(e)
	}
	if json.Unmarshal([]byte(value), &environment) != nil || environment == nil || len(environment) > 32 || len(r.Secrets) > 16 {
		return nil, ErrInvalid
	}
	total := 0
	for name, value := range environment {
		if !approvedName.MatchString(name) || !strings.HasPrefix(name, "APP_") || name == "APP_MODEL_BUNDLE" || name == "APP_MODEL_DIGEST" {
			return nil, ErrInvalid
		}
		total += len(name) + len(value)
	}
	if total > 4096 {
		return nil, ErrInvalid
	}
	if r.Model != "" {
		raw, err := s.ReadArtifact(ctx, sc, r.Model)
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != r.ModelDigest {
			return nil, ErrInvalidArtifact
		}
		if _, err = model.Load(raw, r.ModelDigest); err != nil {
			return nil, ErrInvalidArtifact
		}
		environment["APP_MODEL_BUNDLE"] = string(raw)
		environment["APP_MODEL_DIGEST"] = r.ModelDigest
		total += len("APP_MODEL_BUNDLE") + len(raw) + len("APP_MODEL_DIGEST") + len(r.ModelDigest)
	}
	for _, id := range r.Secrets {
		if len(environment) >= 32 || total >= 4096 {
			return nil, ErrInvalid
		}
		if s.Keys == nil {
			return nil, ErrBusy
		}
		if e = s.Store.db.QueryRowContext(ctx, "SELECT value FROM versions WHERE tenant=? AND project=? AND id=? AND kind='secret'", sc.Tenant, sc.Project, id).Scan(&value); e != nil {
			return nil, notFound(e)
		}
		var record secretRecord
		if json.Unmarshal([]byte(value), &record) != nil || !approvedName.MatchString(record.Name) || len(record.Ciphertext) == 0 || record.KeyReference != s.Keys.Reference() || !strings.HasPrefix(record.Name, "SECRET_") {
			return nil, ErrInvalid
		}
		if _, exists := environment[record.Name]; exists {
			return nil, ErrInvalid
		}
		if e = s.Store.secretAudit(ctx, sc, id, "decrypt_attempt"); e != nil {
			return nil, e
		}
		plain, e := s.Keys.Decrypt(ctx, secrets.Binding{Tenant: sc.Tenant, Project: sc.Project, Version: id, Name: record.Name}, record.Ciphertext)
		if e != nil {
			_ = s.Store.secretAudit(ctx, sc, id, "decrypt_denied")
			return nil, e
		}
		if e = s.Store.secretAudit(ctx, sc, id, "decrypt_success"); e != nil {
			clear(plain)
			return nil, e
		}
		environment[record.Name] = string(plain)
		total += len(record.Name) + len(plain)
		clear(plain)
	}
	if total > 4096 || len(environment) > 32 {
		return nil, ErrInvalid
	}
	return environment, nil
}

// Secret access audit rows have a strict cap and 30-day maximum retention.
func (s *Store) SecretAudit(ctx context.Context, sc Scope) ([]string, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT action FROM secret_audit WHERE tenant=? AND project=? AND at>? ORDER BY id DESC LIMIT 100", sc.Tenant, sc.Project, time.Now().Add(-30*24*time.Hour).UnixMilli())
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var a string
		if e = rows.Scan(&a); e != nil {
			return nil, e
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) BindKey(ctx context.Context, reference string) error {
	if reference == "" {
		return ErrInvalid
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "INSERT INTO key_binding VALUES(1,?) ON CONFLICT DO NOTHING", reference); e != nil {
		return e
	}
	var bound string
	if e = tx.QueryRowContext(ctx, "SELECT reference FROM key_binding WHERE id=1").Scan(&bound); e != nil {
		return e
	}
	if bound != reference {
		return ErrConflict
	}
	return tx.Commit()
}
