// Package gateway is a bounded development-only local HTTP execution service.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/actor"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/invocation"
)

type Config struct {
	Workers, Queue, TenantConcurrency, TelemetryCapacity int
	RequestTimeout, CleanupReserve                       time.Duration
	MaxBodyBytes                                         int64
}

func DefaultConfig() Config {
	return Config{4, 16, 20, 256, 2 * time.Second, 100 * time.Millisecond, abi.MaxBodyBytes}
}

// Runner must return request-owned output, honor context, and release all engine
// leases before returning. Service never retries its effects.
type Runner interface {
	Invoke(context.Context, abi.Request) (engine.FunctionResult, error)
	Close(context.Context) error
	Stats() engine.Stats
}
type LocalRunner struct {
	Engine   *engine.Engine
	Artifact engine.Artifact
}

func (r *LocalRunner) Invoke(ctx context.Context, req abi.Request) (engine.FunctionResult, error) {
	p, t, err := r.Engine.Compile(ctx, r.Artifact, engine.FunctionV1)
	if err != nil {
		return engine.FunctionResult{Timings: t}, err
	}
	defer p.Close()
	result, err := p.Invoke(ctx, req)
	result.Timings.Compile = t.Compile
	result.Timings.CompileWait = t.CompileWait
	result.Timings.CacheHit = t.CacheHit
	return result, err
}
func (r *LocalRunner) Close(ctx context.Context) error { return r.Engine.Close(ctx) }
func (r *LocalRunner) Stats() engine.Stats             { return r.Engine.Stats() }

type Event struct {
	ID                                                string `json:"invocation_id"`
	Tenant                                            string `json:"tenant"`
	Terminal                                          string `json:"terminal"`
	Started, Delivered                                bool
	Admission, Read, Queue, Run, Encode, Write, Total time.Duration
	Engine                                            engine.Timings
}
type Snapshot struct {
	CompileCount                                                                          uint64
	Offered, Admitted, Rejected, Completed, Cancelled, TimedOut, Failed, DroppedTelemetry uint64
	Active, Running, QueueDepth                                                           int
	OldestQueueAge                                                                        time.Duration
	Engine                                                                                engine.Stats
	Actors                                                                                actor.Stats
}
type work struct {
	ctx     context.Context
	request abi.Request
}
type result struct {
	function engine.FunctionResult
	err      error
}
type job struct {
	ctx       context.Context
	request   abi.Request
	response  chan result
	queued    time.Time
	refs      int // HTTP owner plus queued/worker owner; guarded by Service.mu.
	started   bool
	queueTime time.Duration
	admitted  bool
	runStart  time.Time
	runTime   time.Duration
}
type Service struct {
	config    Config
	runner    Runner
	actors    *actor.System
	mu        sync.Mutex
	queue     []*job
	wake      chan struct{}
	root      context.Context
	cancel    context.CancelFunc
	closing   bool
	drained   chan struct{}
	stats     Snapshot
	events    chan Event
	workers   sync.WaitGroup
	closeOnce sync.Once
}

func New(c Config, r Runner) (*Service, error) {
	if r == nil || c.Workers < 1 || c.Workers > 128 || c.Queue < 1 || c.Queue > 4096 || c.TenantConcurrency < 1 || c.TenantConcurrency > c.Workers+c.Queue || c.TelemetryCapacity < 1 || c.TelemetryCapacity > 65536 || c.RequestTimeout <= 0 || c.CleanupReserve <= 0 || c.CleanupReserve >= c.RequestTimeout || c.MaxBodyBytes < 1 || c.MaxBodyBytes > abi.MaxBodyBytes {
		return nil, errors.New("invalid gateway limits")
	}
	actors, err := actor.New(actor.Config{MaxActors: c.Workers, MaxWaiters: c.Workers, EventCapacity: c.Workers * 2})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{config: c, runner: r, actors: actors, wake: make(chan struct{}, c.Workers), root: ctx, cancel: cancel, drained: make(chan struct{}), events: make(chan Event, c.TelemetryCapacity)}
	for i := 0; i < c.Workers; i++ {
		pid, err := actors.Spawn(func() actor.Behavior {
			return actor.ReceiveFunc(func(ctx context.Context, v any) (any, error) { w := v.(work); return r.Invoke(w.ctx, w.request) })
		}, actor.Options{Mailbox: 1, MaxRestarts: 3, RestartWindow: time.Minute, Backoff: time.Millisecond})
		if err != nil {
			cancel()
			_ = actors.Shutdown(context.Background())
			return nil, err
		}
		s.workers.Add(1)
		go s.worker(pid)
	}
	return s, nil
}
func (s *Service) signal() {
	for i := 0; i < s.config.Workers; i++ {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}
func (s *Service) release(j *job) { // lock required
	j.refs--
	if j.refs == 0 {
		s.stats.Active--
		if s.closing && s.stats.Active == 0 {
			close(s.drained)
		}
	}
}
func (s *Service) worker(pid actor.PID) {
	defer s.workers.Done()
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			closing := s.closing
			s.mu.Unlock()
			if closing {
				return
			}
			<-s.wake
			continue
		}
		j := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		j.queueTime = time.Since(j.queued)
		j.started = j.ctx.Err() == nil
		j.runStart = time.Now()
		s.stats.Running++
		s.mu.Unlock()
		var out result
		if err := j.ctx.Err(); err != nil {
			out.err = err
		} else {
			// Resolve deliberately for the NEXT request only; never replay the prior one.
			current, err := s.actors.Current(pid)
			if err != nil {
				out.err = err
			} else {
				pid = current
				v, err := s.actors.Ask(context.Background(), pid, work{j.ctx, j.request})
				out.err = err
				if v != nil {
					out.function = v.(engine.FunctionResult)
				}
			}
		}
		s.mu.Lock()
		j.runTime = time.Since(j.runStart)
		if out.function.Timings.Compile > 0 {
			s.stats.CompileCount++
		}
		s.mu.Unlock()
		j.response <- out
		s.mu.Lock()
		s.stats.Running--
		s.release(j)
		s.mu.Unlock()
	}
}
func (s *Service) Events() <-chan Event { return s.events }
func (s *Service) Snapshot() Snapshot {
	s.mu.Lock()
	st := s.stats
	st.QueueDepth = len(s.queue)
	if len(s.queue) > 0 {
		st.OldestQueueAge = time.Since(s.queue[0].queued)
	}
	s.mu.Unlock()
	st.Engine = s.runner.Stats()
	st.Actors = s.actors.Stats()
	return st
}
func (s *Service) StopAdmission() {
	s.mu.Lock()
	if !s.closing {
		s.closing = true
		if s.stats.Active == 0 {
			close(s.drained)
		}
	}
	s.mu.Unlock()
	s.signal()
}

// Close drains within ctx, then cancels remaining request contexts on expiry.
// Retry to wait for actual cleanup. It never reports success for live handlers.
func (s *Service) Close(ctx context.Context) error {
	s.StopAdmission()
	select {
	case <-s.drained:
	case <-ctx.Done():
		s.cancel()
		return ctx.Err()
	}
	s.workers.Wait()
	if err := s.actors.Shutdown(ctx); err != nil {
		return err
	}
	if err := s.runner.Close(ctx); err != nil {
		return err
	}
	s.closeOnce.Do(func() { s.cancel(); close(s.events) })
	return nil
}
func (s *Service) retire(j *job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Remove a cancelled queued request immediately, not only when workers recover.
	for i, p := range s.queue {
		if p == j {
			copy(s.queue[i:], s.queue[i+1:])
			s.queue[len(s.queue)-1] = nil
			s.queue = s.queue[:len(s.queue)-1]
			s.release(j)
			break
		}
	}
	s.release(j)
}
func publicError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	http.Error(w, code, status)
}
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	deadline := start.Add(s.config.RequestTimeout)
	if d, ok := r.Context().Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	rc := http.NewResponseController(w)
	// net/http enforces these deadlines on actual sockets, including slow readers.
	_ = rc.SetReadDeadline(deadline.Add(-s.config.CleanupReserve))
	_ = rc.SetWriteDeadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline.Add(-s.config.CleanupReserve))
	defer cancel()
	detach := context.AfterFunc(s.root, cancel)
	defer detach()
	s.mu.Lock()
	s.stats.Offered++
	if s.closing || s.stats.Active >= s.config.TenantConcurrency || s.stats.Active >= s.config.Workers+s.config.Queue {
		s.stats.Rejected++
		s.mu.Unlock()
		publicError(w, 503, "capacity_unavailable")
		return
	}
	j := &job{ctx: ctx, refs: 1, response: make(chan result, 1)}
	s.stats.Active++
	s.mu.Unlock()
	event := Event{Tenant: "development", Terminal: "platform_error"}
	defer func() {
		event.Total = time.Since(start)
		s.mu.Lock()
		event.Started = j.started
		event.Queue = j.queueTime
		if j.admitted && !j.started {
			event.Queue = time.Since(j.queued)
		}
		event.Run = j.runTime
		if event.Started && event.Run == 0 {
			event.Run = time.Since(j.runStart)
		}
		if !j.admitted {
			s.stats.Rejected++
		} else {
			switch event.Terminal {
			case "succeeded":
				s.stats.Completed++
			case "invocation_cancelled":
				s.stats.Cancelled++
			case "guest_timeout":
				s.stats.TimedOut++
			default:
				s.stats.Failed++
			}
		}
		select {
		case s.events <- event:
		default:
			s.stats.DroppedTelemetry++
		}
		s.mu.Unlock()
		s.retire(j)
	}()
	fail := func(status int, code string) {
		event.Terminal = code
		writeStart := time.Now()
		publicError(w, status, code)
		event.Write = time.Since(writeStart)
	}
	// Strict origin-form route: no implicit proxy/absolute URL, aliases or routing
	// metadata from caller headers. HEAD is explicitly 405 and never executes.
	if r.URL == nil || r.URL.IsAbs() || r.URL.Host != "" || r.URL.User != nil || r.URL.Fragment != "" || r.URL.EscapedPath() != "/invoke" {
		fail(404, "route_not_found")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(405, "method_not_allowed")
		return
	}
	id, err := invocation.NewID()
	if err != nil {
		fail(500, "platform_error")
		return
	}
	event.ID = id
	w.Header().Set("X-Invocation-ID", id)
	headers, err := abi.FromHTTP(r.Header)
	if err != nil {
		fail(400, "request_invalid")
		return
	}
	if r.ContentLength > s.config.MaxBodyBytes {
		fail(413, "request_too_large")
		return
	}
	event.Admission = time.Since(start)
	readStart := time.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.config.MaxBodyBytes))
	event.Read = time.Since(readStart)
	if err != nil {
		var size *http.MaxBytesError
		var timeout net.Error
		if errors.As(err, &size) {
			fail(413, "request_too_large")
		} else if errors.As(err, &timeout) && timeout.Timeout() {
			fail(504, "guest_timeout")
		} else if ctx.Err() != nil {
			if r.Context().Err() != nil {
				fail(499, "invocation_cancelled")
			} else {
				fail(504, "guest_timeout")
			}
		} else {
			fail(400, "request_invalid")
		}
		return
	}
	d, _ := ctx.Deadline()
	j.request = abi.Request{Method: r.Method, EscapedPath: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery, Headers: headers, Body: body, Metadata: abi.Metadata{InvocationID: id, DeadlineUnixMilli: d.UnixMilli()}}
	if _, err := abi.EncodeRequest(j.request); err != nil {
		fail(400, "request_invalid")
		return
	}
	s.mu.Lock()
	if s.closing || len(s.queue) >= s.config.Queue {
		s.mu.Unlock()
		fail(503, "capacity_unavailable")
		return
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		if r.Context().Err() != nil {
			fail(499, "invocation_cancelled")
		} else {
			fail(504, "guest_timeout")
		}
		return
	}
	j.admitted = true
	s.stats.Admitted++
	j.queued = time.Now()
	j.refs++
	s.queue = append(s.queue, j)
	s.mu.Unlock()
	s.signal()
	var out result
	select {
	case out = <-j.response:
	case <-ctx.Done():
		out.err = ctx.Err()
	}
	event.Engine = out.function.Timings
	if out.err != nil {
		code := invocation.ErrorCode(out.err)
		status := 502
		if code == invocation.Timeout {
			status = 504
		}
		if r.Context().Err() != nil {
			code = invocation.Cancelled
			status = 499
		} else if ctx.Err() != nil || errors.Is(out.err, context.DeadlineExceeded) {
			code = invocation.Timeout
			status = 504
		} else if errors.Is(out.err, actor.ErrFull) || errors.Is(out.err, actor.ErrStopped) || errors.Is(out.err, actor.ErrStale) {
			code = invocation.WorkerUnavailable
			status = 503
		}
		fail(status, string(code))
		return
	}
	// Revalidate adapters as well as real engine output before committing headers.
	encodeStart := time.Now()
	response := out.function.Response
	if _, err := abi.EncodeResponse(response); err != nil {
		fail(502, "platform_error")
		return
	}
	h, err := abi.ToHTTP(response.Headers)
	if err != nil {
		fail(502, "platform_error")
		return
	}
	for name, values := range h {
		w.Header()[name] = values
	}
	w.Header().Set("X-Invocation-ID", id)
	// Guest Content-Length was stripped. 204/304 omit it; 205 explicitly uses zero.
	if response.Status != 204 && response.Status != 304 {
		w.Header().Set("Content-Length", strconv.Itoa(len(response.Body)))
	}
	event.Encode = time.Since(encodeStart)
	writeStart := time.Now()
	w.WriteHeader(response.Status)
	_, err = w.Write(response.Body)
	if err == nil {
		err = rc.Flush()
	}
	event.Write = time.Since(writeStart)
	if err != nil {
		if !time.Now().Before(deadline) {
			event.Terminal = "guest_timeout"
		} else if r.Context().Err() != nil {
			event.Terminal = "invocation_cancelled"
		} else {
			event.Terminal = "response_write_failed"
		}
		return
	}
	event.Terminal = "succeeded"
	event.Delivered = true // Written/flushed, not client acknowledgement.
}
func (s *Service) String() string {
	return fmt.Sprintf("development tenant: workers=%d queue=%d", s.config.Workers, s.config.Queue)
}
