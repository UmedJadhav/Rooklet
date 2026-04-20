package clusterapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/remote"
)

// Diagnostic contains only bounded correlation and outcome fields. It is neither
// the attempt journal nor billing evidence and never includes request/grant data.
type Diagnostic struct {
	Invocation, Attempt, Worker string
	State                       remote.State
	Started                     bool
	Stage, Code, Phase          string `json:",omitempty"`
	Exchanges                   int    `json:",omitempty"`
	PreparationComplete         bool   `json:",omitempty"`
}

type Diagnostics struct {
	mu         sync.Mutex
	closed     bool
	queue      chan Diagnostic
	stop, done chan struct{}
	dropped    atomic.Uint64
}

// NewDiagnostics owns one writer goroutine for its entire lifetime. A blocked
// writer never blocks Offer or creates replacement goroutines. At shutdown Close
// waits only to its caller's deadline; an uninterruptible writer may retain that
// one goroutine until the writer returns or the owning command process exits.
func NewDiagnostics(writer io.Writer, capacity int) (*Diagnostics, error) {
	if writer == nil || capacity < 1 || capacity > 1024 {
		return nil, errors.New("invalid diagnostic sink")
	}
	d := &Diagnostics{queue: make(chan Diagnostic, capacity), stop: make(chan struct{}), done: make(chan struct{})}
	go d.run(writer)
	return d, nil
}
func (d *Diagnostics) Offer(event Diagnostic) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || len(event.Invocation) > 128 || len(event.Attempt) > 128 || len(event.Worker) > 128 || len(event.State) > 32 || len(event.Stage) > 32 || len(event.Code) > 32 || len(event.Phase) > 64 {
		d.dropped.Add(1)
		return
	}
	select {
	case d.queue <- event:
	default:
		d.dropped.Add(1)
	}
}
func (d *Diagnostics) Dropped() uint64 { return d.dropped.Load() }
func (d *Diagnostics) run(writer io.Writer) {
	defer close(d.done)
	defer func() {
		for {
			select {
			case <-d.queue:
				d.dropped.Add(1)
			default:
				return
			}
		}
	}()
	encoder := json.NewEncoder(writer)
	for {
		select {
		case <-d.stop:
			return
		default:
		}
		select {
		case <-d.stop:
			return
		case event := <-d.queue:
			if encoder.Encode(event) != nil {
				d.dropped.Add(1)
			}
		}
	}
}

// Close rejects future offers and discards queued diagnostics. It never attempts
// to flush a stalled sink. The writer is borrowed; Close does not close stdout.
func (d *Diagnostics) Close(ctx context.Context) error {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		close(d.stop)
	}
	d.mu.Unlock()
	select {
	case <-d.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// workerRunner records only enumerated failures and safe supervisor phase data.
// It preserves the exact result/error and offers to the same bounded sink as the
// gateway; a stalled writer cannot hold the runner slot or trigger replay.
type workerRunner struct {
	runner      remote.Runner
	diagnostics *Diagnostics
	worker      string
}

func (r workerRunner) Invoke(ctx context.Context, tenant string, in executor.Request) (executor.Response, executor.Measurement, error) {
	out, measurement, err := r.runner.Invoke(ctx, tenant, in)
	if err != nil {
		code := "runner_failed"
		switch {
		case errors.Is(err, executor.ErrBusy):
			code = "runner_busy"
		case errors.Is(err, context.DeadlineExceeded):
			code = "runner_deadline"
		case errors.Is(err, context.Canceled):
			code = "runner_cancelled"
		}
		stage := "execute"
		if in.Prefetch {
			stage = "prefetch"
		}
		r.diagnostics.Offer(Diagnostic{Invocation: in.Request.Metadata.InvocationID, Worker: r.worker, Stage: stage, Code: code, Phase: measurement.ProtocolPhase, Exchanges: measurement.Exchanges, PreparationComplete: measurement.PreparationComplete})
	}
	return out, measurement, err
}
