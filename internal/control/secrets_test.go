package control

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/secrets"
	"testing"
)

// This test double exercises metadata binding only, never managed-KMS evidence.
type keyFixture struct {
	values   map[string][]byte
	bindings map[string]secrets.Binding
	calls    int
}

func (k *keyFixture) Reference() string { return "test-only-key" }
func (k *keyFixture) Encrypt(_ context.Context, b secrets.Binding, p []byte) ([]byte, error) {
	if k.values == nil {
		k.values = map[string][]byte{}
		k.bindings = map[string]secrets.Binding{}
	}
	id := fmt.Sprint(len(k.values))
	k.values[id] = bytes.Clone(p)
	k.bindings[id] = b
	return []byte(id), nil
}
func (k *keyFixture) Decrypt(_ context.Context, b secrets.Binding, c []byte) ([]byte, error) {
	k.calls++
	if k.bindings[string(c)] != b {
		return nil, secrets.ErrUnavailable
	}
	return bytes.Clone(k.values[string(c)]), nil
}
func TestEncryptedVersionsAndRemoval(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	keys := &keyFixture{}
	s.Keys = keys
	if e := s.Store.CreateVersion(ctx, sc, "config", "config", `{"APP_GREETING":"hello"}`, "config"); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveSecret(ctx, sc, "secret-v1", "SECRET_API_KEY", []byte("do-not-persist"), "secret"); e != nil {
		t.Fatal(e)
	}
	var stored string
	if e := s.Store.db.QueryRow("SELECT value FROM versions WHERE id='secret-v1'").Scan(&stored); e != nil || bytes.Contains([]byte(stored), []byte("do-not-persist")) {
		t.Fatal("plaintext stored", e)
	}
	env, e := s.environment(ctx, sc, Release{Config: "config", Secrets: []string{"secret-v1"}})
	if e != nil || env["SECRET_API_KEY"] != "do-not-persist" {
		t.Fatal(env, e)
	}
	if _, e = s.environment(ctx, Scope{"other", sc.Project}, Release{Config: "config", Secrets: []string{"secret-v1"}}); e == nil {
		t.Fatal("cross tenant secret")
	}
	if e = s.Store.CreateVersion(ctx, sc, "null", "config", "null", "null"); e != nil {
		t.Fatal(e)
	}
	before := keys.calls
	if _, e = s.environment(ctx, sc, Release{Config: "null", Secrets: []string{"secret-v1"}}); !errors.Is(e, ErrInvalid) || keys.calls != before {
		t.Fatal("null config reached decrypt", e)
	}
	if e = s.Store.CreateVersion(ctx, sc, "legacy", "secret", "placeholder-secret", "legacy"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.environment(ctx, sc, Release{Config: "config", Secrets: []string{"legacy"}}); !errors.Is(e, ErrInvalid) {
		t.Fatal("legacy secret accepted", e)
	}
	if e = s.Store.BindKey(ctx, "different-key"); !errors.Is(e, ErrConflict) {
		t.Fatal("key changed silently", e)
	}
	if e = s.Store.CreateEndpoint(ctx, sc, "endpoint", "endpoint"); e != nil {
		t.Fatal(e)
	}
	ready(t, s, sc, "code")
	release(t, s, sc, "release", "code")
	a, e := s.Store.Artifact(ctx, sc, "code")
	if e != nil {
		t.Fatal(e)
	}
	key := objectKey(sc, a)
	if e = s.RemoveTenant(ctx, sc.Tenant); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Objects.Get(ctx, key); !errors.Is(e, blob.ErrMissing) {
		t.Fatal("blob still reachable", e)
	}
	if e = s.Store.CreateEndpoint(ctx, sc, "after", "after"); !errors.Is(e, ErrNotFound) {
		t.Fatal("deletion admitted mutation", e)
	}
	var count int
	if e = s.Store.db.QueryRow("SELECT count(*) FROM versions WHERE tenant=?", sc.Tenant).Scan(&count); e != nil || count != 0 {
		t.Fatal("secret/config retained", count, e)
	}
	if e = s.RemoveTenant(ctx, sc.Tenant); e != nil {
		t.Fatal("deletion retry", e)
	}
}

func TestRemovedTenantNeverReachesKeyService(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	keys := &keyFixture{}
	s.Keys = keys
	if e := s.RemoveTenant(ctx, sc.Tenant); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveSecret(ctx, sc, "late", "SECRET_LATE", []byte("sensitive"), "late"); e != ErrNotFound {
		t.Fatal("removed secret access not denied", e)
	}
	if len(keys.values) != 0 {
		t.Fatal("removed tenant reached key service")
	}
	for _, action := range []string{"encrypt_attempt", "decrypt_attempt", "decrypt_success"} {
		if e := s.Store.secretAudit(ctx, sc, "late", action); e != ErrNotFound {
			t.Fatal("zero-row audit authorized key access", action, e)
		}
	}
}
