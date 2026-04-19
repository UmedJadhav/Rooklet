package remote

import (
	"context"
	"errors"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/executor"
)

func TestSerialRunnerSharesProbePrefetchAndInvocationBudget(t *testing.T) {
	underlying := &testRunner{enter: make(chan struct{}, 1), release: make(chan struct{})}
	runner := SerialRunner(underlying)
	first := make(chan error, 1)
	go func() {
		_, _, err := runner.Invoke(context.Background(), "tenant", executor.Request{Prefetch: true})
		first <- err
	}()
	<-underlying.enter
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := runner.Invoke(cancelled, "tenant", executor.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if underlying.calls.Load() != 1 {
		t.Fatal("concurrent executor admission bypassed gate")
	}
	if _, _, err := runner.Invoke(context.Background(), "tenant", executor.Request{Prefetch: true}); err != executor.ErrBusy {
		t.Fatal("busy gate queued or admitted", err)
	}
	close(underlying.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, _, err := runner.Invoke(context.Background(), "tenant", executor.Request{}); err != nil {
		t.Fatal(err)
	}
	if underlying.calls.Load() != 2 {
		t.Fatal("lost execution")
	}
}

func waitForRunnerWaiter(t *testing.T, runner *serialRunner) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for len(runner.waiters) != 1 {
		select {
		case <-deadline.C:
			t.Fatal("foreground call did not enter bounded waiter")
		case <-tick.C:
		}
	}
}

func TestSerialRunnerForegroundSurvivesPrefetchOverlapOnce(t *testing.T) {
	underlying := &testRunner{enter: make(chan struct{}, 2), release: make(chan struct{})}
	runner := SerialRunner(underlying).(*serialRunner)
	background := make(chan error, 1)
	go func() {
		_, _, err := runner.Invoke(context.Background(), "tenant", executor.Request{Prefetch: true})
		background <- err
	}()
	<-underlying.enter
	foreground := make(chan error, 1)
	go func() {
		_, _, err := runner.Invoke(context.Background(), "tenant", executor.Request{})
		foreground <- err
	}()
	waitForRunnerWaiter(t, runner)
	for _, prefetch := range []bool{false, true} {
		if _, _, err := runner.Invoke(context.Background(), "tenant", executor.Request{Prefetch: prefetch}); err != executor.ErrBusy {
			t.Fatal("excess admission", err)
		}
	}
	if underlying.calls.Load() != 1 {
		t.Fatal("queued call executed concurrently")
	}
	close(underlying.release)
	if err := <-background; err != nil {
		t.Fatal(err)
	}
	if err := <-foreground; err != nil {
		t.Fatal(err)
	}
	if underlying.calls.Load() != 2 || len(runner.waiters) != 0 || len(runner.gate) != 0 {
		t.Fatal("lost, replayed, or retained execution")
	}
}

func TestSerialRunnerWaitingCancellationDoesNotExecute(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "deadline"}[deadline], func(t *testing.T) {
			underlying := &testRunner{enter: make(chan struct{}, 2), release: make(chan struct{})}
			runner := SerialRunner(underlying).(*serialRunner)
			runner.gate <- struct{}{}
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 30*time.Millisecond)
			}
			defer cancel()
			result := make(chan error, 1)
			go func() { _, _, err := runner.Invoke(ctx, "tenant", executor.Request{}); result <- err }()
			waitForRunnerWaiter(t, runner)
			if !deadline {
				cancel()
			}
			err := <-result
			if !(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				t.Fatal(err)
			}
			if underlying.calls.Load() != 0 || len(runner.waiters) != 0 {
				t.Fatal("cancelled waiter executed or leaked")
			}
			<-runner.gate
		})
	}
}

type serialDeadlineRunner struct{ deadline chan time.Time }

func (r serialDeadlineRunner) Invoke(ctx context.Context, _ string, _ executor.Request) (executor.Response, executor.Measurement, error) {
	deadline, _ := ctx.Deadline()
	r.deadline <- deadline
	return executor.Response{}, executor.Measurement{}, nil
}
func TestSerialRunnerWaitSharesWarmAndShorterCallerCutoffs(t *testing.T) {
	for _, budget := range []time.Duration{time.Second, 20 * time.Second} {
		runner := SerialRunner(serialDeadlineRunner{make(chan time.Time, 1)}).(*serialRunner)
		runner.gate <- struct{}{}
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		callerDeadline, _ := ctx.Deadline()
		before := time.Now()
		result := make(chan error, 1)
		go func() { _, _, err := runner.Invoke(ctx, "tenant", executor.Request{}); result <- err }()
		waitForRunnerWaiter(t, runner)
		admittedBy := time.Now().Add(executor.WarmLimit)
		<-runner.gate
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		got := <-runner.runner.(serialDeadlineRunner).deadline
		if got.After(admittedBy) || got.After(callerDeadline) || got.Before(before) {
			t.Fatal("wait escaped bounded cutoff", got)
		}
		if budget < executor.WarmLimit && !got.Equal(callerDeadline) {
			t.Fatal("shorter caller cutoff changed")
		}
	}
}
