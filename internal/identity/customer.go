package identity

import (
	"context"
	"crypto/sha256"
	"fmt"
)

// Onboard creates one personal organization per verified provider subject.
// Deterministic IDs allow repair across the identity and metadata databases.
// Disabled organizations cannot be resurrected by repeated sign-in.
func (s *Store) Onboard(ctx context.Context, subject string) (string, error) {
	if subject == "" || len(subject) > 512 {
		return "", ErrDenied
	}
	tenant := fmt.Sprintf("org-%x", sha256.Sum256([]byte(subject)))[:36]
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	var count int
	if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM tenants WHERE id=?", tenant).Scan(&count); e != nil {
		return "", e
	}
	if count == 0 {
		if _, e = tx.ExecContext(ctx, "INSERT INTO tenants(id) VALUES(?)", tenant); e != nil {
			return "", e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO members VALUES(?,?,'owner')", tenant, subject); e != nil {
			return "", e
		}
	}
	if _, e = member(ctx, tx, subject, Scope{Tenant: tenant, Project: "default"}); e != nil {
		return "", e
	}
	return tenant, tx.Commit()
}

type Organization struct{ ID, Role string }

func (s *Store) Organizations(ctx context.Context, subject string) ([]Organization, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT m.tenant,m.role FROM members m JOIN tenants t ON t.id=m.tenant WHERE m.subject=? AND t.disabled=0 ORDER BY m.tenant LIMIT 100", subject)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Organization{}
	for rows.Next() {
		var o Organization
		if e = rows.Scan(&o.ID, &o.Role); e != nil {
			return nil, e
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
