//go:build linux

package executor

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

type testWriteCloser struct{ bytes.Buffer }

func (*testWriteCloser) Close() error { return nil }

// No real cgroup or subprocess is needed: missing cgroup.events makes retirement
// fail deterministically after a confirmed miss and failed artifact response.
func TestFailedPreparationCleanupQuarantinesBeforeReadmission(t *testing.T) {
	var replies bytes.Buffer
	if err := WriteFrame(&replies, Response{ArtifactMissing: true}); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	close(ready)
	p := &slot{tenant: "tenant", group: t.TempDir(), ready: ready, done: make(chan struct{}), in: &testWriteCloser{}, out: io.NopCloser(&replies)}
	s := &Supervisor{config: Config{Timeout: time.Second, MaxSlots: 1, PerTenant: 1}, slots: []*slot{p}, compileSlots: make(chan struct{}, 1), revoked: map[string]bool{}}
	_, m, err := s.Invoke(context.Background(), "tenant", Request{Wasm: []byte("artifact")})
	if err == nil || m.Cause != "cleanup_failed" || !s.poisoned || p.retireErr == nil || len(s.slots) != 0 || len(s.compileSlots) != 0 {
		t.Fatal(m, err, s.poisoned, p.retireErr, len(s.compileSlots))
	}
	if _, err := s.acquire(context.Background(), "other"); err != ErrFailed {
		t.Fatal("failed cleanup admitted new work", err)
	}
}
