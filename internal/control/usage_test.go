package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/usage"
	"testing"
	"time"
)

func TestDelayedUsageAfterReleaseDeletion(t *testing.T) {
	s, sc := service(t)
	ctx := context.Background()
	m := usage.Meta{Tenant: sc.Tenant, Project: sc.Project, Endpoint: "endpoint", Release: "already-deleted", Invocation: "id", Attempt: "id"}
	if e := s.Store.Usage.Reserve(ctx, m); e != nil {
		t.Fatal(e)
	}
	h := &HTTP{service: s}
	event := usage.Event{Meta: m, ID: "id/succeeded", Phase: "succeeded", Tariff: usage.Tariff, At: time.Now().UnixMicro()}
	b, _ := json.Marshal(usage.Request{Event: &event})
	r := httptest.NewRequest("POST", "/worker/usage/endpoint", bytes.NewReader(b))
	r = r.WithContext(context.WithValue(ctx, principalKey{}, identity.Principal{Scope: identity.Scope{Tenant: sc.Tenant, Project: sc.Project}, Purpose: "invocation", Resource: "endpoint"}))
	w := httptest.NewRecorder()
	h.workerUsage(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	r = httptest.NewRequest("POST", "/worker/usage/endpoint", bytes.NewReader(b))
	r = r.WithContext(context.WithValue(ctx, principalKey{}, identity.Principal{Scope: identity.Scope{Tenant: "other", Project: sc.Project}, Purpose: "invocation", Resource: "endpoint"}))
	w = httptest.NewRecorder()
	h.workerUsage(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
