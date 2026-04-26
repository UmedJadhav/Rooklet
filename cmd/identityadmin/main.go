// Offline administrator bootstrap. Use a verified real-provider subject, or an
// explicitly configured local-mock subject for the local demonstration. This
// command creates no provider users/passwords; online credentials remain required.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/identity"
)

func main() {
	db := flag.String("identity-db", "", "identity database")
	metadata := flag.String("metadata-db", "", "control database")
	issuer := flag.String("issuer", "", "exact HTTPS provider issuer")
	subject := flag.String("subject", "", "verified provider subject")
	tenant := flag.String("tenant", "", "tenant ID")
	project := flag.String("project", "", "initial project ID")
	flag.Parse()
	if *db == "" || *metadata == "" || *subject == "" || *tenant == "" || *project == "" {
		fmt.Fprintln(os.Stderr, "identity-db, metadata-db, issuer, subject, tenant and project required")
		os.Exit(1)
	}
	if e := run(*db, *metadata, *issuer, *subject, *tenant, *project); e != nil {
		fmt.Fprintln(os.Stderr, "bootstrap failed")
		os.Exit(1)
	}
	fmt.Println("provider-bound tenant owner and project created")
}
func run(db, metadata, issuer, subject, tenant, project string) error {
	ctx := context.Background()
	s, e := identity.Open(db)
	if e != nil {
		return e
	}
	defer s.Close()
	if e = s.BindIssuer(ctx, issuer); e != nil {
		return e
	}
	store, e := control.Open(metadata)
	if e != nil {
		return e
	}
	defer store.Close()
	if e = store.BootstrapTenant(ctx, tenant); e != nil {
		return e
	}
	if e = store.CreateProject(ctx, control.Scope{Tenant: tenant, Project: project}, "bootstrap"); e != nil {
		return e
	}
	return s.Bootstrap(ctx, tenant, subject)
}
