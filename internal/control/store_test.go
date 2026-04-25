package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func setup(t *testing.T) (*Store, Scope) {
	t.Helper()
	s, e := Open(filepath.Join(t.TempDir(), "meta.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	sc := Scope{"tenant", "project"}
	ctx := context.Background()
	if e = s.BootstrapTenant(ctx, sc.Tenant); e != nil {
		t.Fatal(e)
	}
	if e = s.CreateProject(ctx, sc, "project"); e != nil {
		t.Fatal(e)
	}
	return s, sc
}
func TestMetadataTransactions(t *testing.T) {
	s, sc := setup(t)
	ctx := context.Background()
	if e := s.CreateEndpoint(ctx, sc, "one", "key"); e != nil {
		t.Fatal(e)
	}
	if e := s.CreateEndpoint(ctx, sc, "one", "key"); e != nil {
		t.Fatal(e)
	}
	if e := s.CreateEndpoint(ctx, sc, "two", "key"); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if _, e := s.Endpoint(ctx, Scope{"other", sc.Project}, "one"); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	if e := s.CreateEndpoint(ctx, sc, "two", "key2"); e != nil {
		t.Fatal(e)
	}
	page, e := s.ListEndpoints(ctx, sc, "", 1)
	if e != nil || len(page) != 1 || page[0].ID != "one" {
		t.Fatal(page, e)
	}
	page, e = s.ListEndpoints(ctx, sc, page[0].ID, 1)
	if e != nil || len(page) != 1 || page[0].ID != "two" {
		t.Fatal(page, e)
	}
}
func TestMigrationFromPreviousSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previous.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("migrations/001.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE schema_version(version INTEGER NOT NULL); INSERT INTO schema_version VALUES(1); INSERT INTO tenants VALUES('tenant'); INSERT INTO projects VALUES('tenant','project'); INSERT INTO endpoints(tenant,project,id) VALUES('tenant','project','retained')"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		e, err := s.Endpoint(context.Background(), Scope{"tenant", "project"}, "retained")
		if err != nil || e.Generation != 0 {
			t.Fatal(e, err)
		}
		var v int
		if err = s.db.QueryRow("SELECT version FROM schema_version").Scan(&v); err != nil || v != 7 {
			t.Fatal(v, err)
		}
		if _, err = s.db.Exec("SELECT * FROM outbox; SELECT * FROM audit; SELECT * FROM pins"); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrationFromCommittedV2(t *testing.T) {
	for _, intermediate := range []bool{false, true} {
		t.Run(fmt.Sprint(intermediate), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "v2.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{"migrations/001.sql", "migrations/002.sql"} {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec(string(b)); err != nil {
					t.Fatal(err)
				}
			}
			if intermediate {
				if _, err = db.Exec("ALTER TABLE outbox ADD COLUMN valid_until INTEGER NOT NULL DEFAULT 0"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = db.Exec("CREATE TABLE schema_version(version INTEGER NOT NULL); INSERT INTO schema_version VALUES(2); INSERT INTO outbox(tenant,project,endpoint,generation,release) VALUES('t','p','e',1,'r')"); err != nil {
				t.Fatal(err)
			}
			db.Close()
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			events, err := s.Pending(context.Background(), 100)
			if err != nil || len(events) != 1 || events[0].ValidUntil != 0 {
				t.Fatal(events, err)
			}
		})
	}
}
