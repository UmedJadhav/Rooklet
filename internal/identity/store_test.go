package identity

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAuthority(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "identity.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	for _, tenant := range []string{"a", "b"} {
		if e = s.Bootstrap(ctx, tenant, "owner-"+tenant); e != nil {
			t.Fatal(e)
		}
	}
	a, e := s.Member(ctx, "owner-a", Scope{"a", "p"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Member(ctx, "owner-a", Scope{"b", "p"}); e != ErrDenied {
		t.Fatal("cross tenant membership", e)
	}
	if e = s.SetMember(ctx, a, "viewer", "viewer"); e != nil {
		t.Fatal(e)
	}
	v, _ := s.Member(ctx, "viewer", a.Scope)
	if !v.Allows("read") || v.Allows("write") || v.Allows("admin") {
		t.Fatal("viewer permissions")
	}
	if _, e = s.Issue(ctx, v, "management", "", time.Hour); e != ErrDenied {
		t.Fatal("viewer mint", e)
	}
	token, e := s.Issue(ctx, a, "management", "", time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	p, e := s.Authenticate(ctx, token)
	if e != nil || p.Scope != a.Scope {
		t.Fatal(p, e)
	}
	next, e := s.Rotate(ctx, a, token, time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Authenticate(ctx, token); e != ErrDenied {
		t.Fatal("old token", e)
	}
	if _, e = s.Authenticate(ctx, next); e != nil {
		t.Fatal(e)
	}
	call, e := s.Issue(ctx, a, "invocation", "endpoint", time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	ip, _ := s.Authenticate(ctx, call)
	if ip.Allows("read") || ip.Resource != "endpoint" {
		t.Fatal("invocation grants management")
	}
	if _, e = s.Issue(ctx, ip, "management", "", time.Hour); e != ErrDenied {
		t.Fatal("purpose escalation")
	}
	if e = s.Revoke(ctx, a, next); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Authenticate(ctx, next); e != ErrDenied {
		t.Fatal("revocation")
	}
	if e = s.Admit(ctx, a, "management", 1); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Admit(ctx, a, "management", 1); e != ErrLimit {
		t.Fatal("restart reset rate", e)
	}
	if e = s.Disable(ctx, a); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Authenticate(ctx, call); e != ErrDenied {
		t.Fatal("disabled token")
	}
	for _, suffix := range []string{"", "-wal"} {
		b, _ := os.ReadFile(path + suffix)
		if bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte(next)) || bytes.Contains(b, []byte(call)) {
			t.Fatal("plaintext token on disk")
		}
	}
}
func TestLiveRole(t *testing.T) {
	s, e := Open(filepath.Join(t.TempDir(), "id.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	ctx := context.Background()
	s.Bootstrap(ctx, "a", "owner")
	a, _ := s.Member(ctx, "owner", Scope{"a", "p"})
	s.SetMember(ctx, a, "developer", "developer")
	d, _ := s.Member(ctx, "developer", a.Scope)
	token, e := s.Issue(ctx, d, "management", "", time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	s.SetMember(ctx, a, "developer", "viewer")
	p, e := s.Authenticate(ctx, token)
	if e != nil || p.Allows("write") {
		t.Fatal("stale role", p, e)
	}
}

func TestIssuerBindingAndVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if e = s.BindIssuer(ctx, "https://issuer-a"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.BindIssuer(ctx, "https://issuer-b"); e != ErrDenied {
		t.Fatal("issuer changed", e)
	}
	if e = s.BindIssuer(ctx, "https://issuer-a"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.db.Exec("UPDATE identity_schema SET version=999"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	if other, e := Open(path); e == nil {
		other.Close()
		t.Fatal("accepted future schema")
	}
}

func TestTokenQuotaAllowsRotation(t *testing.T) {
	s, e := Open(filepath.Join(t.TempDir(), "identity.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	ctx := context.Background()
	s.Bootstrap(ctx, "a", "owner")
	p, _ := s.Member(ctx, "owner", Scope{"a", "p"})
	var first string
	for i := 0; i < 100; i++ {
		token, e := s.Issue(ctx, p, "management", "", time.Hour)
		if e != nil {
			t.Fatal(i, e)
		}
		if i == 0 {
			first = token
		}
	}
	if _, e = s.Issue(ctx, p, "management", "", time.Hour); e != ErrLimit {
		t.Fatal("token quota", e)
	}
	next, e := s.Rotate(ctx, p, first, time.Hour)
	if e != nil {
		t.Fatal("quota prevented rotation", e)
	}
	if _, e = s.Authenticate(ctx, first); e != ErrDenied {
		t.Fatal("old token survived")
	}
	if e = s.Revoke(ctx, p, next); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Issue(ctx, p, "management", "", time.Hour); e != nil {
		t.Fatal("revoked quota not released", e)
	}
}
