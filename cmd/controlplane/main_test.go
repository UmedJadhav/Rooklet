package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"rooklet.local/rooklet/internal/control"
	"testing"
)

func TestSecureStartupNeverBootstrapsDevelopmentScope(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "meta.db")
	store, e := control.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	scope := control.Scope{Tenant: "dev", Project: "dev"}
	if e = bootstrapDevelopment(ctx, store, scope, false); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var count int
	if e = db.QueryRow("SELECT count(*) FROM tenants").Scan(&count); e != nil || count != 0 {
		t.Fatal("secure startup provisioned default tenant", count, e)
	}
	if e = bootstrapDevelopment(ctx, store, scope, true); e != nil {
		t.Fatal(e)
	}
	service := control.NewService(store, nil, nil)
	if e = service.RemoveTenant(ctx, scope.Tenant); e != nil {
		t.Fatal(e)
	}
	if e = bootstrapDevelopment(ctx, store, scope, false); e != nil {
		t.Fatal("deleted default tenant blocks secure startup", e)
	}
	if e = db.QueryRow("SELECT count(*) FROM projects WHERE tenant='dev'").Scan(&count); e != nil || count != 0 {
		t.Fatal("secure startup resurrected project", count, e)
	}
}
