package remote

import (
	"context"

	"rooklet.local/rooklet/internal/executor"
)

// SerialRunner shares a single configured tenant executor slot between bounded
// worker actors, deployment probes and periodic prefetch. It owns no goroutine;
// background prefetch skips a busy gate. At most one foreground call may wait,
// sharing the existing warm/caller cutoff across waiting and execution. Additional
// callers fail immediately; there is no unbounded queue or detached work.
// The underlying supervisor still enforces its own tenant/resource limits.
func SerialRunner(r Runner) Runner {
	return &serialRunner{runner: r, gate: make(chan struct{}, 1), waiters: make(chan struct{}, 1)}
}

type serialRunner struct {
	runner  Runner
	gate    chan struct{}
	waiters chan struct{}
}

func (s *serialRunner) Invoke(ctx context.Context, tenant string, in executor.Request) (executor.Response, executor.Measurement, error) {
	if err := ctx.Err(); err != nil {
		return executor.Response{}, executor.Measurement{}, err
	}
	select {
	case s.gate <- struct{}{}:
	default:
		if err := ctx.Err(); err != nil {
			return executor.Response{}, executor.Measurement{}, err
		}
		if in.Prefetch {
			return executor.Response{}, executor.Measurement{}, executor.ErrBusy
		}
		select {
		case s.waiters <- struct{}{}:
		default:
			return executor.Response{}, executor.Measurement{}, executor.ErrBusy
		}
		// Waiting consumes the warm budget; it cannot acquire a fresh cold
		// allowance afterward. Caller cancellation still wins before execution.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, executor.WarmLimit)
		defer cancel()
		select {
		case s.gate <- struct{}{}:
			<-s.waiters
		case <-ctx.Done():
			<-s.waiters
			return executor.Response{}, executor.Measurement{}, ctx.Err()
		}
	}
	defer func() { <-s.gate }()
	if err := ctx.Err(); err != nil {
		return executor.Response{}, executor.Measurement{}, err
	}
	return s.runner.Invoke(ctx, tenant, in)
}
