package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http/httptest"
	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/validator"
	"strings"
	"testing"
)

type checkValidator struct{ err error }

func (v checkValidator) Validate(context.Context, []byte) error { return v.err }

func service(t *testing.T) (*Service, Scope) {
	s, sc := setup(t)
	b, e := blob.NewServer(t.TempDir(), strings.Repeat("x", 32))
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(b)
	t.Cleanup(func() { server.Close(); b.Close() })
	client, e := blob.NewClient(server.URL, strings.Repeat("x", 32))
	if e != nil {
		t.Fatal(e)
	}
	return NewService(s, client, checkValidator{}), sc
}
func ready(t *testing.T, s *Service, sc Scope, id string) {
	t.Helper()
	ctx := context.Background()
	data := []byte("fixture-" + id)
	_, err := s.Store.Allocate(ctx, sc, id, fmt.Sprintf("%x", sha256.Sum256(data)), "code", int64(len(data)), id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Upload(ctx, sc, id, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if err = s.Finalize(ctx, sc, id); err != nil {
		t.Fatal(err)
	}
}
func TestUploadRecoveryFencingAndPolicy(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	data := []byte("content")
	a, e := s.Store.Allocate(ctx, sc, "artifact", fmt.Sprintf("%x", sha256.Sum256(data)), "code", 7, "allocate")
	if e != nil {
		t.Fatal(e)
	}
	a, e = s.Store.claim(ctx, sc, a.ID, "allocated", "uploading")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Objects.Put(ctx, objectKey(sc, a), bytes.NewReader(data), 7); e != nil {
		t.Fatal(e)
	}
	// Simulate a lost controller lease after the real HTTP blob transaction committed.
	if _, e = s.Store.db.Exec("UPDATE artifacts SET lease=0"); e != nil {
		t.Fatal(e)
	}
	if e = s.Reconcile(ctx, 100); e != nil {
		t.Fatal(e)
	}
	if e = s.Store.finish(ctx, sc, a, "uploaded", ""); !errors.Is(e, ErrConflict) {
		t.Fatal("stale owner", e)
	}
	if e = s.Finalize(ctx, sc, a.ID); e != nil {
		t.Fatal(e)
	}
	if e = s.Finalize(ctx, sc, a.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReadArtifact(ctx, Scope{"other", sc.Project}, a.ID); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	s.Validator = checkValidator{validator.ErrRejected}
	data = []byte("bad")
	_, e = s.Store.Allocate(ctx, sc, "bad", fmt.Sprintf("%x", sha256.Sum256(data)), "code", 3, "bad")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Upload(ctx, sc, "bad", bytes.NewReader(data)); e != nil {
		t.Fatal(e)
	}
	if e = s.Finalize(ctx, sc, "bad"); !errors.Is(e, ErrInvalidArtifact) {
		t.Fatal(e)
	}
	a, e = s.Store.Artifact(ctx, sc, "bad")
	if e != nil || a.State != "failed" {
		t.Fatal(a, e)
	}
}
