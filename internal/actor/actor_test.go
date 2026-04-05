package actor

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func system(t *testing.T) *System {
	t.Helper()
	s, e := New(Config{8, 8, 8})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		ctx, c := context.WithTimeout(context.Background(), time.Second)
		defer c()
		if e := s.Shutdown(ctx); e != nil {
			t.Error(e)
		}
	})
	return s
}
func ask(t *testing.T, s *System, p PID, v any) any {
	t.Helper()
	ctx, c := context.WithTimeout(context.Background(), time.Second)
	defer c()
	r, e := s.Ask(ctx, p, v)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestSerialIdentity(t *testing.T) {
	s := system(t)
	p, _ := s.Spawn(func() Behavior {
		n := 0
		return ReceiveFunc(func(context.Context, any) (any, error) { n++; return n, nil })
	}, Options{Mailbox: 8})
	for i := 1; i <= 100; i++ {
		if ask(t, s, p, nil) != i {
			t.Fatal("counter")
		}
	}
	other := system(t)
	if e := other.Send(context.Background(), p, nil); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
}
func TestBoundedLateReplyAndStop(t *testing.T) {
	s := system(t)
	started := make(chan struct{})
	release := make(chan struct{})
	p, _ := s.Spawn(func() Behavior {
		return ReceiveFunc(func(ctx context.Context, v any) (any, error) { close(started); <-release; return v, nil })
	}, Options{Mailbox: 1})
	ctx, c := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, e := s.Ask(ctx, p, "first"); done <- e }()
	<-started
	if e := s.Send(context.Background(), p, "queued"); e != nil {
		t.Fatal(e)
	}
	if e := s.Send(context.Background(), p, "full"); e != ErrFull {
		t.Fatal(e)
	}
	c()
	if e := <-done; !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if s.Stats().Waiters != 0 {
		t.Fatal("waiter leak")
	}
	stopctx, stopcancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stopcancel()
	if e := s.Stop(stopctx, p, false); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	close(release)
	if e := s.Stop(context.Background(), p, false); e != nil {
		t.Fatal(e)
	}
	if s.Stats().Queued != 0 {
		t.Fatal("queue leak")
	}
}
func TestSendStopRace(t *testing.T) {
	for trial := 0; trial < 20; trial++ {
		s := system(t)
		p, _ := s.Spawn(func() Behavior { return ReceiveFunc(func(context.Context, any) (any, error) { return nil, nil }) }, Options{Mailbox: 2})
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					e := s.Send(context.Background(), p, j)
					if e != nil && e != ErrFull && e != ErrStopped {
						t.Error(e)
					}
				}
			}()
		}
		if e := s.Stop(context.Background(), p, true); e != nil {
			t.Fatal(e)
		}
		wg.Wait()
		if e := s.Shutdown(context.Background()); e != nil {
			t.Fatal(e)
		}
	}
}
func TestRestartGenerationAndStorm(t *testing.T) {
	s := system(t)
	var factories atomic.Int32
	p, _ := s.Spawn(func() Behavior {
		factories.Add(1)
		n := 0
		return ReceiveFunc(func(_ context.Context, v any) (any, error) {
			if v == "panic" {
				panic("private")
			}
			n++
			return n, nil
		})
	}, Options{Mailbox: 2, MaxRestarts: 2, RestartWindow: time.Minute, Backoff: time.Millisecond})
	if ask(t, s, p, nil) != 1 {
		t.Fatal("initial")
	}
	for i := 0; i < 3; i++ {
		ctx, c := context.WithTimeout(context.Background(), time.Second)
		_, e := s.Ask(ctx, p, "panic")
		c()
		if e != ErrPanic {
			t.Fatal(e)
		}
		if i == 2 {
			break
		}
		deadline := time.Now().Add(time.Second)
		old := p
		for {
			p, e = s.Current(old)
			if e != nil {
				t.Fatal(e)
			}
			if p.Generation != old.Generation {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no restart")
			}
			time.Sleep(time.Millisecond)
		}
		if e := s.Send(context.Background(), old, nil); e != ErrStale {
			t.Fatal(e)
		}
		if ask(t, s, p, nil) != 1 {
			t.Fatal("state not replaced")
		}
	}
	if e := s.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if factories.Load() != 3 {
		t.Fatal(factories.Load())
	}
}
func TestChildrenIdleAndCancellation(t *testing.T) {
	s := system(t)
	factory := func() Behavior { return ReceiveFunc(func(context.Context, any) (any, error) { return nil, nil }) }
	parent, _ := s.Spawn(factory, Options{Mailbox: 1})
	child, _ := s.Spawn(factory, Options{Mailbox: 1, Parent: parent})
	if e := s.Stop(context.Background(), parent, false); e != nil {
		t.Fatal(e)
	}
	if e := s.Stop(context.Background(), child, false); e != nil {
		t.Fatal(e)
	}
	p, _ := s.Spawn(factory, Options{Mailbox: 1, IdleTimeout: 100 * time.Millisecond})
	for i := 0; i < 5; i++ {
		ask(t, s, p, nil)
		time.Sleep(20 * time.Millisecond)
	}
	deadline := time.Now().Add(time.Second)
	for s.Stats().Actors != 0 {
		if time.Now().After(deadline) {
			t.Fatal("idle actor retained")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestWaiterCapacityAndCooperativeShutdown(t *testing.T) {
	s := system(t)
	started := make(chan struct{})
	p, _ := s.Spawn(func() Behavior {
		return ReceiveFunc(func(ctx context.Context, _ any) (any, error) { close(started); <-ctx.Done(); return nil, ctx.Err() })
	}, Options{Mailbox: 1})
	done := make(chan error, 1)
	go func() { _, e := s.Ask(context.Background(), p, nil); done <- e }()
	<-started
	ctx, c := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer c()
	if e := s.Shutdown(ctx); e != context.DeadlineExceeded {
		t.Fatal(e)
	}
	if e := s.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	<-done
	if st := s.Stats(); st.Actors != 0 || st.Waiters != 0 {
		t.Fatal(st)
	}
}
