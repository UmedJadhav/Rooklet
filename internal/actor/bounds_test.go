package actor

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaiterAdmissionAndCapacityWake(t *testing.T) {
	s, err := New(Config{MaxActors: 1, MaxWaiters: 1, EventCapacity: 8})
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	p, err := s.Spawn(func() Behavior {
		return ReceiveFunc(func(_ context.Context, v any) (any, error) {
			once.Do(func() { close(started); <-release })
			return v, nil
		})
	}, Options{Mailbox: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() { _, e := s.Ask(ctx, p, "first"); first <- e }()
	<-started
	if err := s.SendWait(context.Background(), p, "cannot-wait"); err != ErrFull {
		t.Fatal(err)
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), p, "queued"); err != nil {
		t.Fatal(err)
	}
	deadline, c := context.WithTimeout(context.Background(), 10*time.Millisecond)
	if err := s.SendWait(deadline, p, "expired"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	c()
	if s.Stats().Waiters != 0 {
		t.Fatal("cancelled waiter retained")
	}
	wake := make(chan error, 1)
	go func() {
		ctx, c := context.WithTimeout(context.Background(), time.Second)
		defer c()
		wake <- s.SendWait(ctx, p, "after-space")
	}()
	close(release)
	if err := <-wake; err != nil {
		t.Fatal(err)
	}
	stop, c := context.WithTimeout(context.Background(), time.Second)
	defer c()
	if err := s.Shutdown(stop); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.Actors != 0 || st.Waiters != 0 || st.Queued != 0 {
		t.Fatal(st)
	}
}

func TestFactoryPanicBudget(t *testing.T) {
	s, err := New(Config{MaxActors: 1, MaxWaiters: 1, EventCapacity: 16})
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	_, err = s.Spawn(func() Behavior { n.Add(1); panic("factory") }, Options{Mailbox: 1, MaxRestarts: 2, RestartWindow: time.Minute, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case e := <-s.Events():
			if e.Kind == "stopped" {
				if n.Load() != 3 {
					t.Fatal(n.Load())
				}
				if st := s.Stats(); st.Actors != 0 {
					t.Fatal(st)
				}
				return
			}
		case <-timer.C:
			t.Fatal("restart storm did not stop")
		}
	}
}

func TestSendWaitStopWake(t *testing.T) {
	s := system(t)
	started, release := make(chan struct{}), make(chan struct{})
	p, _ := s.Spawn(func() Behavior {
		return ReceiveFunc(func(context.Context, any) (any, error) { close(started); <-release; return nil, nil })
	}, Options{Mailbox: 1})
	if e := s.Send(context.Background(), p, nil); e != nil {
		t.Fatal(e)
	}
	<-started
	if e := s.Send(context.Background(), p, nil); e != nil {
		t.Fatal(e)
	}
	waiting := make(chan error, 1)
	go func() { waiting <- s.SendWait(context.Background(), p, nil) }()
	deadline := time.Now().Add(time.Second)
	for s.Stats().Waiters != 1 {
		if time.Now().After(deadline) {
			t.Fatal("waiter not registered")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, c := context.WithCancel(context.Background())
	c()
	_ = s.Stop(ctx, p, false)
	if e := <-waiting; e != ErrStopped {
		t.Fatal(e)
	}
	close(release)
}
func TestParentRetiresChildWithoutExplicitChildStop(t *testing.T) {
	s := system(t)
	f := func() Behavior { return ReceiveFunc(func(context.Context, any) (any, error) { return nil, nil }) }
	p, _ := s.Spawn(f, Options{Mailbox: 1})
	child, _ := s.Spawn(f, Options{Mailbox: 1, Parent: p})
	if e := s.Stop(context.Background(), p, false); e != nil {
		t.Fatal(e)
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case e := <-s.Events():
			if e.PID == child && e.Kind == "stopped" {
				if s.Stats().Actors != 0 {
					t.Fatal(s.Stats())
				}
				return
			}
		case <-timer.C:
			t.Fatal("child not retired")
		}
	}
}
func TestQueuedAskFailsOnPanicWithoutReplay(t *testing.T) {
	s := system(t)
	started, release := make(chan struct{}), make(chan struct{})
	var executed atomic.Int32
	p, _ := s.Spawn(func() Behavior {
		return ReceiveFunc(func(_ context.Context, v any) (any, error) {
			if v == "panic" {
				close(started)
				<-release
				panic("fail")
			}
			executed.Add(1)
			return nil, nil
		})
	}, Options{Mailbox: 2, MaxRestarts: 1, RestartWindow: time.Minute, Backoff: time.Millisecond})
	first, queued := make(chan error, 1), make(chan error, 1)
	go func() { _, e := s.Ask(context.Background(), p, "panic"); first <- e }()
	<-started
	go func() { _, e := s.Ask(context.Background(), p, "queued"); queued <- e }()
	deadline := time.Now().Add(time.Second)
	for s.Stats().Queued != 1 {
		if time.Now().After(deadline) {
			t.Fatal("not queued")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	if e := <-first; e != ErrPanic {
		t.Fatal(e)
	}
	if e := <-queued; e != ErrRestarted {
		t.Fatal(e)
	}
	if executed.Load() != 0 {
		t.Fatal("replayed")
	}
}
