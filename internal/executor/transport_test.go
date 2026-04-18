package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"rooklet.local/rooklet/abi"
	"testing"
	"time"
)

func TestReferenceExchangeNeverReplaysOutcome(t *testing.T) {
	for _, tc := range []struct {
		name      string
		responses []Response
		exchanges int
		fail      bool
	}{
		{"cold", []Response{{ArtifactMissing: true}, {CompileNanos: 9}, {CacheHit: true, Response: abi.Response{Status: 200}}}, 3, false},
		{"warm", []Response{{CacheHit: true}, {CacheHit: true, Response: abi.Response{Status: 200}}}, 2, false},
		{"repeated-miss", []Response{{ArtifactMissing: true}, {ArtifactMissing: true}}, 2, true},
		{"ambiguous", []Response{{ArtifactMissing: true, Response: abi.Response{Status: 200}}}, 1, true},
		{"ambiguous-error", []Response{{ArtifactMissing: true, Error: "guest_timeout"}}, 1, true},
		{"guest-outcome", []Response{{Error: "guest_timeout"}}, 1, false},
		{"transport-before-response", nil, 1, true},
		{"transport-after-miss", []Response{{ArtifactMissing: true}}, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var replies, requests bytes.Buffer
			for _, response := range tc.responses {
				if err := WriteFrame(&replies, response); err != nil {
					t.Fatal(err)
				}
			}
			data := []byte("test artifact")
			_, m, err := exchangeInvocation(context.Background(), &requests, &replies, Request{Wasm: data})
			if (err != nil) != tc.fail || m.exchanges != tc.exchanges {
				t.Fatalf("%+v %v", m, err)
			}
			for i := 0; i < tc.exchanges; i++ {
				var in Request
				if err := ReadFrame(&requests, &in); err != nil {
					t.Fatal(err)
				}
				if in.ArtifactDigest != fmt.Sprintf("%x", sha256.Sum256(data)) || (i == 0 && len(in.Wasm) != 0) || (len(in.Wasm) > 0 && !bytes.Equal(in.Wasm, data)) || (len(in.Wasm) > 0 && !in.Prefetch) {
					t.Fatal("wrong transfer", in)
				}
			}
			if requests.Len() != 0 {
				t.Fatal("extra exchange")
			}
		})
	}
}

func TestReferenceInputBoundsAndCancellation(t *testing.T) {
	for _, in := range []Request{{Wasm: make([]byte, MaxArtifact+1)}, {ArtifactDigest: "invalid"}, {Wasm: []byte("data"), ArtifactDigest: fmt.Sprintf("%064x", 1)}} {
		var requests bytes.Buffer
		_, m, err := exchangeInvocation(context.Background(), &requests, bytes.NewReader(nil), in)
		if err == nil || requests.Len() != 0 || m.exchanges != 0 {
			t.Fatal("invalid input transmitted", m, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var requests bytes.Buffer
	_, m, err := exchangeInvocation(ctx, &requests, bytes.NewReader(nil), Request{Wasm: []byte("data")})
	if err == nil || m.exchanges != 0 {
		t.Fatal("cancelled request sent", m, err)
	}
	var replies bytes.Buffer
	WriteFrame(&replies, Response{ArtifactMissing: true})
	ctx, cancel = context.WithCancel(context.Background())
	_, m, err = exchangeInvocation(ctx, &requests, &cancelReader{Reader: &replies, cancel: cancel}, Request{Wasm: []byte("data")})
	if err == nil || m.exchanges != 1 {
		t.Fatal("cancelled fallback sent", m, err)
	}
}

type cancelReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r *cancelReader) Read(p []byte) (int, error) { n, e := r.Reader.Read(p); r.cancel(); return n, e }

type failFrameWriter struct{ calls, failAt int }

func (w *failFrameWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == w.failAt {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}
func TestFailedExchangeRetainsProtocolPhaseWithoutClaimingWorkerProgress(t *testing.T) {
	for _, test := range []struct {
		name      string
		miss      bool
		failWrite int
		phase     string
		count     int
	}{
		{"reference-write", false, 1, "reference_write", 1},
		{"reference-read", false, 0, "reference_response_wait", 1},
		{"artifact-write", true, 3, "artifact_write", 2},
		{"artifact-read", true, 0, "artifact_response_wait", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var replies bytes.Buffer
			if test.miss {
				if err := WriteFrame(&replies, Response{ArtifactMissing: true}); err != nil {
					t.Fatal(err)
				}
			}
			writer := &failFrameWriter{failAt: test.failWrite}
			_, m, err := exchangeInvocation(context.Background(), writer, &replies, Request{Wasm: []byte("artifact")})
			if err == nil || m.phase != test.phase || m.exchanges != test.count || m.artifactMiss != test.miss || m.responseReceived {
				t.Fatalf("measurement=%+v error=%v", m, err)
			}
			if m.frameWrite.Bytes == 0 {
				t.Fatal("encoded byte count lost")
			}
		})
	}
}
func TestCompletedExchangeMarksOnlyValidatedResponseAvailable(t *testing.T) {
	var replies, requests bytes.Buffer
	WriteFrame(&replies, Response{CacheHit: true})
	if err := WriteFrame(&replies, Response{CacheHit: true, CompileNanos: 0, GuestExecuteNanos: 12, Response: abi.Response{Status: 200}}); err != nil {
		t.Fatal(err)
	}
	out, m, err := exchangeInvocation(context.Background(), &requests, &replies, Request{Wasm: []byte("artifact")})
	if err != nil || m.phase != "completed" || !m.responseReceived || m.artifactMiss || out.GuestExecuteNanos != 12 {
		t.Fatal(out, m, err)
	}
}

type stalledPipe struct{ entered, release chan struct{} }

func (p *stalledPipe) Write([]byte) (int, error) {
	close(p.entered)
	<-p.release
	return 0, io.ErrClosedPipe
}
func (p *stalledPipe) Read([]byte) (int, error) { close(p.entered); <-p.release; return 0, io.EOF }
func TestStalledExchangeRetainsElapsedPhaseWhenOwnerClosesPipe(t *testing.T) {
	for _, phase := range []string{"reference_write", "reference_response_wait", "artifact_response_wait"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pipe := &stalledPipe{entered: make(chan struct{}), release: make(chan struct{})}
			var requests, replies bytes.Buffer
			var writer io.Writer = &requests
			var reader io.Reader = pipe
			if phase == "reference_write" {
				writer = pipe
				reader = &replies
			}
			if phase == "artifact_response_wait" {
				if err := WriteFrame(&replies, Response{ArtifactMissing: true}); err != nil {
					t.Fatal(err)
				}
				reader = io.MultiReader(&replies, pipe)
			}
			type result struct {
				measurement exchangeMeasurement
				err         error
			}
			done := make(chan result, 1)
			go func() {
				_, m, err := exchangeInvocation(ctx, writer, reader, Request{Wasm: []byte("artifact")})
				done <- result{m, err}
			}()
			select {
			case <-pipe.entered:
			case <-time.After(5 * time.Second):
				close(pipe.release)
				t.Fatal("exchange never reached stall")
			}
			cancel()
			// The supervisor owns transport shutdown. Cancellation does not replay a frame.
			close(pipe.release)
			var got result
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("exchange did not terminate after pipe closure")
			}
			m := got.measurement
			if got.err == nil || m.phase != phase || m.responseReceived {
				t.Fatal(m, got.err)
			}
			want := 1
			if phase == "artifact_response_wait" {
				want = 2
			}
			if m.exchanges != want || m.artifactMiss != (want == 2) {
				t.Fatal("unexpected replay or missing miss attribution", m)
			}
			if phase == "reference_write" {
				if m.writeNanos <= 0 || m.readNanos != 0 {
					t.Fatal("write stall timing lost", m)
				}
			} else if m.readNanos <= 0 {
				t.Fatal("response stall timing lost", m)
			}
		})
	}
}
