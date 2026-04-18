package executor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"time"
)

type exchangeMeasurement struct {
	phase                                    string
	artifactMiss, responseReceived, prepared bool
	preparationNanos, compileNanos           int64
	frameWrite                               FrameTiming
	hashNanos, writeNanos, readNanos         int64
	exchanges                                int
}

type exchangePolicy struct {
	started           time.Time
	preparation, warm time.Duration
	// The owner closes pipes and kills its process on phase expiry. Failed
	// preparation retains its permit until supervisor retirement/quarantine.
	interrupt      func()
	acquireCompile func() error
	releaseCompile func()
	beforeExecute  func() error
}

func validRequestArtifact(in Request) bool {
	return len(in.Wasm) <= MaxArtifact && (in.ArtifactDigest == "" || ValidArtifactDigest(in.ArtifactDigest))
}

func exchangeInvocation(ctx context.Context, writer io.Writer, reader io.Reader, in Request) (Response, exchangeMeasurement, error) {
	return exchangePrepared(ctx, writer, reader, in, exchangePolicy{})
}

// Demand prepares code without a guest, then executes one reference. Only the
// initial preparation miss authorizes an artifact frame; execution never replays.
func exchangePrepared(ctx context.Context, writer io.Writer, reader io.Reader, in Request, policy exchangePolicy) (Response, exchangeMeasurement, error) {
	var out Response
	var m exchangeMeasurement
	if err := ctx.Err(); err != nil {
		return out, m, err
	}
	if !validRequestArtifact(in) {
		return out, m, ErrFailed
	}
	if policy.started.IsZero() {
		policy.started = time.Now()
	}
	wire := Request{Prefetch: true, ArtifactDigest: in.ArtifactDigest}
	if len(in.Wasm) > 0 {
		start := time.Now()
		digest := sha256.Sum256(in.Wasm)
		wire.ArtifactDigest = fmt.Sprintf("%x", digest)
		m.hashNanos = int64(time.Since(start))
		if in.ArtifactDigest != "" && in.ArtifactDigest != wire.ArtifactDigest {
			return out, m, ErrFailed
		}
	}
	deadline := func(duration time.Duration) time.Time {
		if duration == 0 {
			return time.Time{}
		}
		return policy.started.Add(duration)
	}
	prepDeadline, warmDeadline := deadline(policy.preparation), deadline(policy.warm)
	lookupDeadline := warmDeadline
	if lookupDeadline.IsZero() || (!prepDeadline.IsZero() && prepDeadline.Before(lookupDeadline)) {
		lookupDeadline = prepDeadline
	}
	exchange := func(request Request, cutoff time.Time) error {
		phaseCtx := ctx
		cancel := func() {}
		if !cutoff.IsZero() {
			phaseCtx, cancel = context.WithDeadline(ctx, cutoff)
		}
		defer cancel()
		m.responseReceived = false
		if !request.Prefetch {
			m.phase = "execute_pending"
		}
		if err := phaseCtx.Err(); err != nil {
			return err
		}
		m.exchanges++
		prefix := "reference"
		if len(request.Wasm) > 0 {
			prefix = "artifact"
		}
		if !request.Prefetch {
			prefix = "execute"
		}
		m.phase = prefix + "_write"
		ioExchange := func() error {
			var timing FrameTiming
			start := time.Now()
			err := WriteFrameTimed(writer, request, &timing)
			m.writeNanos += int64(time.Since(start))
			m.frameWrite.EncodeNanos += timing.EncodeNanos
			m.frameWrite.PipeWriteNanos += timing.PipeWriteNanos
			m.frameWrite.Bytes += timing.Bytes
			if err != nil {
				return err
			}
			m.phase = prefix + "_response_wait"
			start = time.Now()
			out = Response{}
			err = ReadFrame(reader, &out)
			m.readNanos += int64(time.Since(start))
			if err == nil && (!validResponse(out) || (request.Prefetch && (!validPreparedResponse(out) || (len(request.Wasm) == 0 && (out.CompileNanos != 0 || (out.Error == "" && !out.ArtifactMissing && !out.CacheHit)))))) {
				return ErrFailed
			}
			if err == nil {
				m.responseReceived = true
				m.phase = "response_received"
			}
			return err
		}
		if policy.interrupt == nil {
			return ioExchange()
		}
		done := make(chan error, 1)
		go func() { done <- ioExchange() }()
		select {
		case err := <-done:
			if phaseCtx.Err() != nil {
				return phaseCtx.Err()
			}
			return err
		case <-phaseCtx.Done():
			policy.interrupt()
			<-done
			return phaseCtx.Err()
		}
	}
	if err := exchange(wire, lookupDeadline); err != nil {
		return out, m, err
	}
	if out.ArtifactMissing {
		m.artifactMiss = true
		if len(in.Wasm) == 0 {
			return out, m, ErrFailed
		}
		if err := ctx.Err(); err != nil {
			return out, m, err
		}
		if policy.acquireCompile != nil {
			if err := policy.acquireCompile(); err != nil {
				return out, m, err
			}
		}
		wire.Wasm = in.Wasm
		if err := exchange(wire, prepDeadline); err != nil {
			return out, m, err
		}
		if out.ArtifactMissing {
			return out, m, ErrFailed
		}
	}
	if out.Error != "" {
		return out, m, nil
	}
	m.prepared = true
	m.preparationNanos = int64(time.Since(policy.started))
	m.compileNanos = out.CompileNanos
	if policy.releaseCompile != nil {
		policy.releaseCompile()
	}
	if in.Prefetch {
		m.phase = "completed"
		return out, m, nil
	}
	m.responseReceived = false
	m.phase = "execute_pending"
	if policy.beforeExecute != nil {
		if err := policy.beforeExecute(); err != nil {
			return out, m, err
		}
	}
	prepared, digest := out, wire.ArtifactDigest
	wire = in
	wire.Wasm, wire.ArtifactDigest = nil, digest
	cutoff := warmDeadline
	if m.artifactMiss && policy.warm > 0 {
		cutoff = time.Now().Add(policy.warm)
	}
	if err := exchange(wire, cutoff); err != nil {
		return out, m, err
	}
	if out.ArtifactMissing || out.CompileNanos != 0 {
		m.responseReceived = false
		return out, m, ErrFailed
	}
	out.CompileNanos, out.ArtifactNanos, out.CacheHit = prepared.CompileNanos, prepared.ArtifactNanos, prepared.CacheHit
	m.phase = "completed"
	return out, m, nil
}
