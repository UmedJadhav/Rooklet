// Package actor provides bounded, cooperative, process-local actors.
package actor

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrFull      = errors.New("actor capacity full")
	ErrStopped   = errors.New("actor stopped")
	ErrStale     = errors.New("stale actor generation")
	ErrPanic     = errors.New("actor handler panicked")
	ErrRestarted = errors.New("actor restarted; message not replayed")
)

type PID struct{ System, ID, Generation uint64 }
type Behavior interface {
	Receive(context.Context, any) (any, error)
}
type ReceiveFunc func(context.Context, any) (any, error)

func (f ReceiveFunc) Receive(ctx context.Context, v any) (any, error) { return f(ctx, v) }

type Factory func() Behavior

type Config struct{ MaxActors, MaxWaiters, EventCapacity int }
type Options struct {
	Mailbox                             int
	Parent                              PID
	MaxRestarts                         int
	RestartWindow, Backoff, IdleTimeout time.Duration
}
type Event struct {
	PID, Parent PID
	Kind        string
}
type reply struct {
	value any
	err   error
}
type envelope struct {
	id    uint64
	ctx   context.Context
	value any
	reply chan reply
}
type entry struct {
	pid             PID
	factory         Factory
	opts            Options
	mailbox         chan envelope
	changed         chan struct{}
	done            chan struct{}
	ctx             context.Context
	cancel          context.CancelFunc
	stopping, drain bool
}
type Stats struct {
	Actors, Waiters, Queued int
	DroppedEvents           uint64
}
type System struct {
	mu          sync.Mutex
	id, next    uint64
	actors      map[uint64]*entry
	closing     bool
	maxActors   int
	waiters     chan struct{}
	events      chan Event
	dropped     uint64
	correlation atomic.Uint64
}

var systems atomic.Uint64

func New(c Config) (*System, error) {
	if c.MaxActors < 1 || c.MaxActors > 4096 || c.MaxWaiters < 1 || c.MaxWaiters > 65536 || c.EventCapacity < 1 || c.EventCapacity > 65536 {
		return nil, errors.New("invalid actor limits")
	}
	s := &System{maxActors: c.MaxActors, id: systems.Add(1), actors: make(map[uint64]*entry), waiters: make(chan struct{}, c.MaxWaiters), events: make(chan Event, c.EventCapacity)}
	return s, nil
}

// Events is a bounded best-effort supervisor feed. Dropped events are counted.
// Restart policy is installed by the supervisor at Spawn, never by a message.
func (s *System) Events() <-chan Event { return s.events }
func (s *System) notify(e *entry, kind string) {
	select {
	case s.events <- Event{e.pid, e.opts.Parent, kind}:
	default:
		s.dropped++
	}
}
func (s *System) wake(e *entry) { close(e.changed); e.changed = make(chan struct{}) }
func (s *System) find(pid PID) (*entry, error) {
	if pid.System != s.id {
		return nil, ErrStale
	}
	e := s.actors[pid.ID]
	if e == nil {
		return nil, ErrStopped
	}
	if e.pid != pid {
		return nil, ErrStale
	}
	return e, nil
}
func (s *System) Spawn(factory Factory, o Options) (PID, error) {
	if factory == nil || o.Mailbox < 1 || o.Mailbox > 65536 || o.MaxRestarts < 0 || o.MaxRestarts > 100 || o.Backoff < 0 || o.Backoff > time.Minute || o.IdleTimeout < 0 || o.MaxRestarts > 0 && (o.RestartWindow <= 0 || o.Backoff <= 0) {
		return PID{}, errors.New("invalid actor options")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return PID{}, ErrStopped
	}
	if len(s.actors) >= s.maxActors {
		return PID{}, ErrFull
	}
	if o.Parent != (PID{}) {
		p, err := s.find(o.Parent)
		if err != nil {
			return PID{}, err
		}
		if p.stopping {
			return PID{}, ErrStopped
		}
	}
	s.next++
	ctx, cancel := context.WithCancel(context.Background())
	e := &entry{pid: PID{s.id, s.next, 1}, factory: factory, opts: o, mailbox: make(chan envelope, o.Mailbox), changed: make(chan struct{}), done: make(chan struct{}), ctx: ctx, cancel: cancel}
	s.actors[e.pid.ID] = e
	go s.run(e)
	return e.pid, nil
}

// Current resolves an identity after restart. Callers must deliberately opt into
// the new generation; old queued requests are never replayed.
func (s *System) Current(pid PID) (PID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pid.System != s.id {
		return PID{}, ErrStale
	}
	e := s.actors[pid.ID]
	if e == nil || e.stopping {
		return PID{}, ErrStopped
	}
	return e.pid, nil
}
func (s *System) acquire() bool {
	select {
	case s.waiters <- struct{}{}:
		return true
	default:
		return false
	}
}
func (s *System) enqueue(ctx context.Context, pid PID, m envelope, wait bool) error {
	for {
		s.mu.Lock()
		e, err := s.find(pid)
		if err == nil && e.stopping {
			err = ErrStopped
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			s.mu.Unlock()
			return err
		}
		select {
		case e.mailbox <- m:
			s.wake(e)
			s.mu.Unlock()
			return nil
		default:
		}
		changed := e.changed
		s.mu.Unlock()
		if !wait {
			return ErrFull
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// Send transfers ownership only on nil. Cancellation after enqueue cannot undo
// effects. Mutable data must be copied by the sender before this call.
func (s *System) Send(ctx context.Context, pid PID, v any) error {
	return s.enqueue(ctx, pid, envelope{ctx: ctx, value: v}, false)
}
func (s *System) SendWait(ctx context.Context, pid PID, v any) error {
	if !s.acquire() {
		return ErrFull
	}
	defer func() { <-s.waiters }()
	return s.enqueue(ctx, pid, envelope{ctx: ctx, value: v}, true)
}

// Ask uses one bounded waiter and a private capacity-one reply channel; there is
// no response map. Correlation IDs never reuse a live waiter. Late replies cannot
// block a handler and become collectible with their envelope.
func (s *System) Ask(ctx context.Context, pid PID, v any) (any, error) {
	if !s.acquire() {
		return nil, ErrFull
	}
	defer func() { <-s.waiters }()
	m := envelope{id: s.correlation.Add(1), ctx: ctx, value: v, reply: make(chan reply, 1)}
	if err := s.enqueue(ctx, pid, m, false); err != nil {
		return nil, err
	}
	select {
	case r := <-m.reply:
		return r.value, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func respond(m envelope, v any, err error) {
	if m.reply != nil {
		select {
		case m.reply <- reply{v, err}:
		default:
		}
	}
}
func (s *System) stop(e *entry, drain bool) {
	if !e.stopping {
		e.stopping = true
		e.drain = drain
		s.notify(e, "draining")
	}
	if !drain {
		e.drain = false
		e.cancel()
	}
	s.wake(e)
}
func (s *System) Stop(ctx context.Context, pid PID, drain bool) error {
	s.mu.Lock()
	e, err := s.find(pid)
	if errors.Is(err, ErrStopped) {
		s.mu.Unlock()
		return nil
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.stop(e, drain)
	s.mu.Unlock()
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown is retryable. Expiry cancels remaining work but does not claim that
// arbitrary native Go handlers have stopped. A later call can await their exit.
func (s *System) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	entries := make([]*entry, 0, len(s.actors))
	for _, e := range s.actors {
		s.stop(e, true)
		entries = append(entries, e)
	}
	s.mu.Unlock()
	for _, e := range entries {
		select {
		case <-e.done:
		case <-ctx.Done():
			s.mu.Lock()
			for _, e := range s.actors {
				s.stop(e, false)
			}
			s.mu.Unlock()
			return ctx.Err()
		}
	}
	return nil
}
func (s *System) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{Actors: len(s.actors), Waiters: len(s.waiters), DroppedEvents: s.dropped}
	for _, e := range s.actors {
		st.Queued += len(e.mailbox)
	}
	return st
}
func construct(f Factory) (b Behavior, panicked bool) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	b = f()
	return b, b == nil
}
func receive(b Behavior, ctx context.Context, v any) (result any, err error, panicked bool) {
	defer func() {
		if recover() != nil {
			err = ErrPanic
			panicked = true
		}
	}()
	result, err = b.Receive(ctx, v)
	return
}
func (s *System) discard(e *entry, err error) {
	for {
		select {
		case m := <-e.mailbox:
			respond(m, nil, err)
		default:
			return
		}
	}
}

// Children are cancelled before a parent generation is replaced or retired.
// They remain registered/charged until their own loops actually exit.
func (s *System) stopChildren(e *entry) {
	for _, child := range s.actors {
		if child.opts.Parent == e.pid {
			s.stop(child, false)
		}
	}
}
func (s *System) run(e *entry) {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		e.cancel()
		s.stopChildren(e)
		s.discard(e, ErrStopped)
		delete(s.actors, e.pid.ID)
		s.notify(e, "stopped")
		s.wake(e)
		close(e.done)
	}()
	var timer *time.Timer
	var idle <-chan time.Time
	if e.opts.IdleTimeout > 0 {
		timer = time.NewTimer(e.opts.IdleTimeout)
		idle = timer.C
		defer timer.Stop()
	}
	resetIdle := func() {
		if timer != nil {
			timer.Stop()
			select {
			case <-timer.C:
			default:
			}
			timer.Reset(e.opts.IdleTimeout)
		}
	}
	b, failed := construct(e.factory)
	restarts := make([]time.Time, 0, e.opts.MaxRestarts)
	for {
		if failed {
			s.mu.Lock()
			s.notify(e, "panic")
			s.stopChildren(e)
			s.discard(e, ErrRestarted)
			now := time.Now()
			keep := restarts[:0]
			for _, t := range restarts {
				if now.Sub(t) < e.opts.RestartWindow {
					keep = append(keep, t)
				}
			}
			restarts = keep
			if e.stopping || len(restarts) >= e.opts.MaxRestarts {
				s.mu.Unlock()
				return
			}
			restarts = append(restarts, now)
			e.pid.Generation++
			s.notify(e, "restarting")
			s.wake(e)
			s.mu.Unlock()
			backoff := time.NewTimer(e.opts.Backoff)
			select {
			case <-backoff.C:
			case <-e.ctx.Done():
				backoff.Stop()
				return
			}
			b, failed = construct(e.factory)
			resetIdle()
			continue
		}
		s.mu.Lock()
		if e.stopping && (!e.drain || len(e.mailbox) == 0) {
			s.mu.Unlock()
			return
		}
		changed := e.changed
		s.mu.Unlock()
		select {
		case <-e.ctx.Done():
			return
		case <-changed:
			continue
		case <-idle:
			s.mu.Lock()
			if len(e.mailbox) == 0 {
				s.stop(e, true)
			}
			s.mu.Unlock()
			resetIdle()
		case m := <-e.mailbox:
			s.mu.Lock()
			s.wake(e)
			stopped := e.stopping && !e.drain
			s.mu.Unlock()
			if stopped {
				respond(m, nil, ErrStopped)
				continue
			}
			if err := m.ctx.Err(); err != nil {
				respond(m, nil, err)
				continue
			}
			ctx, cancel := context.WithCancel(m.ctx)
			detach := context.AfterFunc(e.ctx, cancel)
			result, err, panicHit := receive(b, ctx, m.value)
			detach()
			cancel()
			respond(m, result, err)
			failed = panicHit
			resetIdle()
		}
	}
}
