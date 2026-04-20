package clusterapp

import (
	"context"
	"errors"
	"testing"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
)

type diagnosticRunnerFunc func(context.Context, string, executor.Request) (executor.Response, executor.Measurement, error)

func (f diagnosticRunnerFunc) Invoke(ctx context.Context, tenant string, in executor.Request) (executor.Response, executor.Measurement, error) {
	return f(ctx, tenant, in)
}

func TestWorkerRunnerPreservesFailuresAndBoundsDiagnostics(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{executor.ErrBusy, "runner_busy"}, {context.DeadlineExceeded, "runner_deadline"},
		{context.Canceled, "runner_cancelled"}, {errors.New("private error content"), "runner_failed"},
	} {
		t.Run(test.code, func(t *testing.T) {
			// A full non-draining queue models a stalled diagnostic writer.
			diagnostics := &Diagnostics{queue: make(chan Diagnostic, 1)}
			calls := 0
			m := executor.Measurement{ProtocolPhase: "execute_pending", Exchanges: 2, PreparationComplete: true}
			runner := workerRunner{worker: "worker-home", diagnostics: diagnostics, runner: diagnosticRunnerFunc(func(context.Context, string, executor.Request) (executor.Response, executor.Measurement, error) {
				calls++
				return executor.Response{}, m, test.err
			})}
			request := executor.Request{Request: abi.Request{Metadata: abi.Metadata{InvocationID: "correlation"}}, Environment: map[string]string{"private": "secret"}}
			for i := 0; i < 2; i++ {
				_, got, err := runner.Invoke(context.Background(), "tenant", request)
				if err != test.err || got != m {
					t.Fatal("runner outcome changed")
				}
			}
			if calls != 2 || diagnostics.Dropped() != 1 {
				t.Fatal("unexpected replay or blocking diagnostics")
			}
			event := <-diagnostics.queue
			if event.Code != test.code || event.Stage != "execute" || event.Invocation != "correlation" || event.Phase != m.ProtocolPhase || event.Exchanges != 2 || !event.PreparationComplete {
				t.Fatalf("wrong diagnostic: %+v", event)
			}
			request.Prefetch = true
			_, _, _ = runner.Invoke(context.Background(), "tenant", request)
			if event = <-diagnostics.queue; event.Stage != "prefetch" {
				t.Fatal(event)
			}
		})
	}
}
