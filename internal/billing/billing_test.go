package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	_ "modernc.org/sqlite"
	"path/filepath"
	"rooklet.local/rooklet/internal/usage"
	"testing"
	"time"
)

func stores(t *testing.T) (*Store, *usage.Store) {
	db, e := sql.Open("sqlite", filepath.Join(t.TempDir(), "billing.db"))
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	u, e := usage.Init(db)
	if e != nil {
		t.Fatal(e)
	}
	s, e := New(db)
	if e != nil {
		t.Fatal(e)
	}
	return s, u
}
func TestMockLifecycleReplayAndOrdering(t *testing.T) {
	ctx := context.Background()
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 0, 2}} {
		s, u := stores(t)
		now := time.Now().Unix()
		events := []Event{{"paid", "t", "paid", 3, 0, now}, {"credit", "t", "credit", 2, 1, now}, {"failed-old", "t", "failed", 1, 0, now}}
		for _, i := range order {
			data, _ := json.Marshal(events[i])
			for range 3 {
				if e := s.Apply(ctx, data, s.Sign(data)); e != nil {
					t.Fatal(e)
				}
			}
		}
		inv, e := s.Invoice(ctx, "t")
		if e != nil || inv.Credits != 1 || inv.State != "active" || inv.LastSequence != 3 {
			t.Fatal(inv, e)
		}
		m := usage.Meta{Tenant: "t", Project: "p", Endpoint: "e", Release: "r", Invocation: "one", Attempt: "one"}
		if e = u.Reserve(ctx, m); e != nil {
			t.Fatal(e)
		}
		failure := Event{"failure", "t", "failed", 4, 0, now}
		b, _ := json.Marshal(failure)
		if e = s.Apply(ctx, b, "00"); e != ErrInvalid {
			t.Fatal("bad signature", e)
		}
		if e = s.Apply(ctx, b, s.Sign(b)); e != nil {
			t.Fatal(e)
		}
		m.Invocation = "grace"
		m.Attempt = "grace"
		if e = u.Reserve(ctx, m); e != nil {
			t.Fatal("traffic during grace", e)
		}
		// Expired grace persists and denies new admission, existing usage stays intact.
		if _, e = s.DB.Exec("UPDATE usage_entitlements SET until=? WHERE tenant='t'", now-1); e != nil {
			t.Fatal(e)
		}
		m.Invocation = "expired"
		m.Attempt = "expired"
		if e = u.Reserve(ctx, m); e != usage.ErrLimit {
			t.Fatal(e)
		}
		failure.ID = "too-old"
		failure.At = now - 301
		b, _ = json.Marshal(failure)
		s.Now = func() time.Time { return time.Unix(now-301, 0) }
		signature := s.Sign(b)
		s.Now = time.Now
		if e = s.Apply(ctx, b, signature); e != ErrInvalid {
			t.Fatal("stale signature accepted")
		}
		// Old business events remain deliverable with a fresh signed delivery envelope.
		if e = s.Apply(ctx, b, s.Sign(b)); e != nil {
			t.Fatal("delayed event", e)
		}
		first, e := s.Checkout(ctx, "t", "key")
		if e != nil {
			t.Fatal(e)
		}
		again, e := s.Checkout(ctx, "t", "key")
		if e != nil || first != again {
			t.Fatal(first, again, e)
		}
	}
}
func TestMockEventIDsAreTenantScoped(t *testing.T) {
	s, _ := stores(t)
	ctx := context.Background()
	for _, tenant := range []string{"a", "b"} {
		v := Event{ID: "event-1", Tenant: tenant, Kind: "credit", Sequence: 1, Amount: 2, At: time.Now().Unix()}
		b, _ := json.Marshal(v)
		if e := s.Apply(ctx, b, s.Sign(b)); e != nil {
			t.Fatal(e)
		}
	}
	reopened, e := New(s.DB)
	if e != nil {
		t.Fatal(e)
	}
	for _, tenant := range []string{"a", "b"} {
		invoice, e := reopened.Invoice(ctx, tenant)
		if e != nil || invoice.Credits != 2 {
			t.Fatal(invoice, e)
		}
	}
}
