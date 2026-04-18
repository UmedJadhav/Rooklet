package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
)

func TestPreparationRejectsEveryGuestEvidenceBeforeResend(t *testing.T) {
	for _, miss := range []bool{false, true} {
		for _, bad := range []Response{
			{InstantiateNanos: 1}, {GuestExecuteNanos: 1}, {ExecuteNanos: 1}, {GuestMemoryBytes: 1},
			{Logs: []byte("guest")}, {Response: abi.Response{Status: 200}},
			{Response: abi.Response{Body: []byte("guest")}}, {Response: abi.Response{Headers: []abi.Header{{Name: "X", Value: "guest"}}}},
		} {
			bad.ArtifactMissing = miss
			bad.CacheHit = !miss
			var replies, requests bytes.Buffer
			WriteFrame(&replies, bad)
			acquired := false
			_, m, err := exchangePrepared(context.Background(), &requests, &replies, Request{Wasm: []byte("artifact")}, exchangePolicy{acquireCompile: func() error { acquired = true; return nil }})
			if err == nil || m.exchanges != 1 || acquired || m.responseReceived {
				t.Fatal("guest-bearing preparation accepted", miss, bad, m, err)
			}
		}
	}
}

func TestPreparedExecutionIsReferenceOnlyAndNeverReplays(t *testing.T) {
	for _, final := range []Response{{ArtifactMissing: true}, {CompileNanos: 1}, {Error: "guest_timeout"}, {CacheHit: true, Response: abi.Response{Status: 200}}} {
		var replies, requests bytes.Buffer
		for _, r := range []Response{{ArtifactMissing: true}, {CompileNanos: 123}, final} {
			WriteFrame(&replies, r)
		}
		acquired, released := 0, 0
		out, m, err := exchangePrepared(context.Background(), &requests, &replies, Request{Wasm: []byte("artifact"), Environment: map[string]string{"SECRET": "private"}, Request: abi.Request{Body: []byte("request")}}, exchangePolicy{acquireCompile: func() error { acquired++; return nil }, releaseCompile: func() { released++ }})
		wantFail := final.ArtifactMissing || final.CompileNanos != 0
		if (err != nil) != wantFail || acquired != 1 || released != 1 || m.exchanges != 3 || !m.prepared || m.compileNanos != 123 {
			t.Fatal(out, m, err, acquired, released)
		}
		for i := 0; i < 3; i++ {
			var r Request
			if err := ReadFrame(&requests, &r); err != nil {
				t.Fatal(err)
			}
			if i < 2 && (!r.Prefetch || len(r.Environment) != 0 || len(r.Request.Body) != 0) {
				t.Fatal("guest data sent during preparation", r)
			}
			if i == 2 && (r.Prefetch || len(r.Wasm) != 0 || string(r.Request.Body) != "request") {
				t.Fatal("execution not reference-only", r)
			}
		}
		if wantFail && m.responseReceived {
			t.Fatal("invalid execute response marked available", m)
		}
		if requests.Len() != 0 {
			t.Fatal("replayed execution")
		}
		if !wantFail && (out.CompileNanos != 123 || out.CacheHit) {
			t.Fatal("cold timing lost", out)
		}
	}
}

func TestCompilePermitSaturationAndAbortOwnership(t *testing.T) {
	for _, busy := range []bool{false, true} {
		var replies, requests bytes.Buffer
		WriteFrame(&replies, Response{ArtifactMissing: true})
		held, released := false, false
		_, m, err := exchangePrepared(context.Background(), &requests, &replies, Request{Wasm: []byte("artifact")}, exchangePolicy{acquireCompile: func() error {
			if busy {
				return ErrBusy
			}
			held = true
			return nil
		}, releaseCompile: func() { released = true }})
		if err == nil || released || held == busy {
			t.Fatal(m, err, held, released)
		}
		if busy && (!errors.Is(err, ErrBusy) || m.exchanges != 1) {
			t.Fatal("busy compiler accepted bytes", m, err)
		}
		if !busy && m.exchanges != 2 {
			t.Fatal("failed preparation not charged", m)
		}
	}
	var replies, requests bytes.Buffer
	WriteFrame(&replies, Response{CacheHit: true})
	_, _, err := exchangePrepared(context.Background(), &requests, &replies, Request{Prefetch: true}, exchangePolicy{acquireCompile: func() error { t.Fatal("warm lookup charged compiler"); return ErrBusy }})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPhaseExpiryClosesAndJoinsBlockedTransport(t *testing.T) {
	for _, shorterCaller := range []bool{false, true} {
		parent, child := net.Pipe()
		defer parent.Close()
		defer child.Close()
		ctx, cancel := context.WithCancel(context.Background())
		if shorterCaller {
			ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
		}
		defer cancel()
		var interrupted atomic.Bool
		done := make(chan error, 1)
		go func() {
			var in Request
			if err := ReadFrame(child, &in); err != nil {
				done <- err
				return
			}
			WriteFrame(child, Response{ArtifactMissing: true})
			if err := ReadFrame(child, &in); err != nil {
				done <- err
				return
			}
			var b [1]byte
			_, err := child.Read(b[:])
			done <- err
		}()
		start := time.Now()
		_, m, err := exchangePrepared(ctx, parent, parent, Request{Wasm: []byte("artifact")}, exchangePolicy{started: start, preparation: 40 * time.Millisecond, warm: time.Second, interrupt: func() { interrupted.Store(true); parent.Close() }})
		if !errors.Is(err, context.DeadlineExceeded) || !interrupted.Load() || m.phase != "artifact_response_wait" || m.responseReceived || m.exchanges != 2 {
			t.Fatal(m, err)
		}
		select {
		case err := <-done:
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("transport not joined")
		}
		if time.Since(start) > time.Second {
			t.Fatal("deadline ignored")
		}
	}
}

func TestCancellationAfterPreparationCannotStartGuest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var replies, requests bytes.Buffer
	WriteFrame(&replies, Response{CacheHit: true})
	_, m, err := exchangePrepared(ctx, &requests, &replies, Request{}, exchangePolicy{releaseCompile: cancel})
	if !errors.Is(err, context.Canceled) || m.exchanges != 1 || !m.prepared || m.responseReceived || m.phase != "execute_pending" {
		t.Fatal(m, err)
	}
}

func TestRevokedPreparationCannotExecute(t *testing.T) {
	var replies, requests bytes.Buffer
	WriteFrame(&replies, Response{CacheHit: true})
	_, m, err := exchangePrepared(context.Background(), &requests, &replies, Request{}, exchangePolicy{beforeExecute: func() error { return ErrFailed }})
	if err != ErrFailed || m.exchanges != 1 || m.responseReceived || m.phase != "execute_pending" {
		t.Fatal(m, err)
	}
}
