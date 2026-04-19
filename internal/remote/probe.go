package remote

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
)

// Probe is internal, authenticated deployment preparation. It never takes a
// customer-provided ready/capacity Boolean. The configured worker executes the
// immutable code with its normal isolated runner and finite admission budget.
type Probe struct {
	Tenant, Project, Endpoint, Digest string
	Wasm                              []byte
	Environment                       map[string]string
	Request                           abi.Request
}

func (w *Worker) probe(ctx context.Context, p *Probe) error {
	if p == nil || w.ProbeScope == nil || p.Tenant != w.ProbeScope.Tenant || p.Project != w.ProbeScope.Project || p.Endpoint != w.ProbeScope.Endpoint || len(p.Wasm) == 0 || len(p.Wasm) > executor.MaxArtifact || fmt.Sprintf("%x", sha256.Sum256(p.Wasm)) != p.Digest {
		return ErrProtocol
	}
	w.mu.Lock()
	if w.draining || w.active >= len(w.pids) {
		w.mu.Unlock()
		return ErrUnavailable
	}
	w.active++
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.active--; w.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(ctx, executor.InvocationLimit)
	defer cancel()
	// Prefetch validates ABI/import policy without executing mutable guest state.
	out, _, err := w.runner.Invoke(ctx, p.Tenant, executor.Request{Wasm: p.Wasm, ArtifactDigest: p.Digest, Prefetch: true})
	if err != nil {
		return err
	}
	if out.Error != "" {
		return ErrUnavailable
	}
	deadline, _ := ctx.Deadline()
	p.Request.Metadata = abi.Metadata{InvocationID: "regional-synthetic", DeadlineUnixMilli: deadline.UnixMilli()}
	out, _, err = w.runner.Invoke(ctx, p.Tenant, executor.Request{Wasm: p.Wasm, ArtifactDigest: p.Digest, Environment: p.Environment, Request: p.Request})
	if err != nil {
		return err
	}
	if out.Error != "" || out.Response.Status < 200 || out.Response.Status >= 300 {
		return ErrUnavailable
	}
	return nil
}
func (c Client) Probe(ctx context.Context, p Probe) error {
	return c.Exchange(ctx, Request{Version: Version, Operation: "probe", Probe: &p}, func(conn net.Conn) error {
		var reply Reply
		if err := ReadFrame(conn, &reply); err != nil {
			return err
		}
		if reply.Version != Version || reply.Code != "ready" {
			return ErrUnavailable
		}
		return nil
	})
}
