package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestModelReleaseBindingAndRollback(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(s.Store.CreateEndpoint(ctx, sc, "endpoint", "ep"))
	must(s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config"))
	ready(t, s, sc, "code")
	raw, e := os.ReadFile("../../models/sensor-v1/bundle.json")
	must(e)
	for i, id := range []string{"model-one", "model-two"} {
		data := bytes.Clone(raw)
		if i == 1 {
			data = bytes.Replace(data, []byte(`"threshold":0.2`), []byte(`"threshold":0.8`), 1)
		}
		checksum := fmt.Sprintf("%x", sha256.Sum256(data))
		_, e = s.Store.Allocate(ctx, sc, id, checksum, "model", int64(len(data)), id)
		must(e)
		must(s.Upload(ctx, sc, id, bytes.NewReader(data)))
		must(s.Finalize(ctx, sc, id))
		// A maintenance tick between two artifact uploads must not consume their
		// initial deployment window.
		must(s.Collect(ctx, 100))
		r, e := s.Store.CreateRelease(ctx, sc, Release{ID: id, Endpoint: "endpoint", Artifact: "code", Config: "config", Model: id, ABI: "function-abi-v1"}, "release-"+id)
		must(e)
		if r.ModelDigest != checksum {
			t.Fatal("unbound digest")
		}
		env, e := s.environment(ctx, sc, r)
		must(e)
		if env["APP_MODEL_BUNDLE"] != string(data) || env["APP_MODEL_DIGEST"] != checksum {
			t.Fatal("wrong environment")
		}
		r.ModelDigest = strings.Repeat("0", 64)
		if _, e = s.environment(ctx, sc, r); e == nil {
			t.Fatal("forged digest")
		}
	}
	_, e = s.Store.Publish(ctx, sc, "endpoint", "model-one", 0, "p1")
	must(e)
	_, e = s.Store.Publish(ctx, sc, "endpoint", "model-two", 1, "p2")
	must(e)
	_, e = s.Store.Rollback(ctx, sc, "endpoint", "model-one", 2, "rollback")
	must(e)
	ep, e := s.Store.Endpoint(ctx, sc, "endpoint")
	must(e)
	if ep.Active != "model-one" || ep.Generation != 3 {
		t.Fatal(ep)
	}
	must(s.Store.CreateVersion(ctx, sc, "spoof", "config", `{"APP_MODEL_DIGEST":"forged"}`, "spoof"))
	if _, e = s.environment(ctx, sc, Release{Config: "spoof"}); e == nil {
		t.Fatal("reserved environment accepted")
	}
	must(s.Store.CreateVersion(ctx, sc, "large", "config", `{"APP_LARGE":"`+strings.Repeat("x", 3500)+`"}`, "large"))
	r, e := s.Store.Release(ctx, sc, "model-one")
	must(e)
	r.Config = "large"
	if _, e = s.environment(ctx, sc, r); e == nil {
		t.Fatal("combined quota bypass")
	}
}

func TestExpiredUnreferencedCodeAndModelRefuseNewRelease(t *testing.T) {
	for _, kind := range []string{"code", "model"} {
		t.Run(kind, func(t *testing.T) {
			s, sc := service(t)
			ctx := context.Background()
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			must(s.Store.CreateEndpoint(ctx, sc, "endpoint", "ep"))
			must(s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config"))
			ready(t, s, sc, "code")
			raw, e := os.ReadFile("../../models/sensor-v1/bundle.json")
			must(e)
			_, e = s.Store.Allocate(ctx, sc, "model", fmt.Sprintf("%x", sha256.Sum256(raw)), "model", int64(len(raw)), "model")
			must(e)
			must(s.Upload(ctx, sc, "model", bytes.NewReader(raw)))
			must(s.Finalize(ctx, sc, "model"))
			must(s.Collect(ctx, 100))
			for _, id := range []string{"code", "model"} {
				a, e := s.Store.Artifact(ctx, sc, id)
				must(e)
				if a.GCAfter != 0 {
					t.Fatal("initial allocation grace lost", a)
				}
			}
			// Grace is measured from allocation (15 minutes), NOT reset by validation.
			// Expiry makes an orphan eligible for marking; an additional Retention elapses
			// before deletion. Marking immediately fences all new release references.
			_, e = s.Store.db.Exec("UPDATE artifacts SET expires=1 WHERE id=?", kind)
			must(e)
			must(s.Collect(ctx, 100))
			a, e := s.Store.Artifact(ctx, sc, kind)
			must(e)
			if a.GCAfter == 0 {
				t.Fatal("expired orphan not marked")
			}
			_, e = s.Store.CreateRelease(ctx, sc, Release{ID: "late", Endpoint: "endpoint", Artifact: "code", Config: "config", Model: "model", ABI: "function-abi-v1"}, "late")
			if e != ErrConflict {
				t.Fatal("marked artifact acquired reference", e)
			}
		})
	}
}
