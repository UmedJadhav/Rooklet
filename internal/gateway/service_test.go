package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/actor"
	"rooklet.local/rooklet/internal/engine"
)

type fakeRunner struct {
	call   func(context.Context, abi.Request) (engine.FunctionResult, error)
	closed atomic.Bool
}

func (f *fakeRunner) Invoke(ctx context.Context, r abi.Request) (engine.FunctionResult, error) {
	return f.call(ctx, r)
}
func (f *fakeRunner) Close(context.Context) error { f.closed.Store(true); return nil }
func (f *fakeRunner) Stats() engine.Stats         { return engine.Stats{} }
func newService(t *testing.T, c Config, f *fakeRunner) *Service {
	t.Helper()
	s, e := New(c, f)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if e := s.Close(ctx); e != nil {
			t.Error(e)
		}
	})
	return s
}
func echo(_ context.Context, r abi.Request) (engine.FunctionResult, error) {
	return engine.FunctionResult{Response: abi.Response{Status: 200, Body: append([]byte(nil), r.Body...)}}, nil
}
func invoke(s *Service, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/invoke", bytes.NewBufferString(body)))
	return w
}
func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("condition timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestHTTPBoundaries(t *testing.T) {
	c := DefaultConfig()
	c.MaxBodyBytes = 4
	s := newService(t, c, &fakeRunner{call: echo})
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{{"POST", "/invoke", "abcd", 200}, {"POST", "/invoke", "abcde", 413}, {"HEAD", "/invoke", "", 405}, {"GET", "/invoke", "", 405}, {"POST", "http://example.com/invoke", "", 404}, {"POST", "/%69nvoke", "", 404}, {"POST", "/invoke?q=%XX", "", 400}, {"POST", "/else", "", 404}} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body)))
		if w.Code != tc.status {
			t.Errorf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "/invoke", nil)
	r.Header.Set("X-Bad", "bad\r\nvalue")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}
func TestQueueQuotaCancellationAndLease(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	c := DefaultConfig()
	c.Workers = 1
	c.Queue = 1
	c.TenantConcurrency = 2
	c.RequestTimeout = 200 * time.Millisecond
	c.CleanupReserve = 20 * time.Millisecond
	s := newService(t, c, &fakeRunner{call: func(ctx context.Context, r abi.Request) (engine.FunctionResult, error) {
		close(started)
		<-release
		return echo(ctx, r)
	}})
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- invoke(s, "first") }()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan struct{})
	go func() {
		defer close(second)
		r := httptest.NewRequest("POST", "/invoke", nil).WithContext(ctx)
		s.ServeHTTP(httptest.NewRecorder(), r)
	}()
	waitFor(t, func() bool { return s.Snapshot().QueueDepth == 1 })
	if w := invoke(s, "rejected"); w.Code != 503 {
		t.Fatal(w.Code)
	}
	cancel()
	<-second
	if s.Snapshot().QueueDepth != 0 {
		t.Fatal("cancelled queue retained")
	}
	if w := <-first; w.Code != 504 {
		t.Fatal(w.Code)
	}
	if st := s.Snapshot(); st.Active != 1 || st.Running != 1 {
		t.Fatal("capacity released before handler cleanup", st)
	}
	close(release)
	waitFor(t, func() bool { return s.Snapshot().Active == 0 })
	if st := s.Snapshot(); st.Cancelled != 1 || st.TimedOut != 1 || st.Rejected != 1 {
		t.Fatal(st)
	}
}
func TestPanicAndFreshBuffers(t *testing.T) {
	var calls atomic.Int32
	c := DefaultConfig()
	c.Workers = 1
	c.TenantConcurrency = 17
	s := newService(t, c, &fakeRunner{call: func(ctx context.Context, r abi.Request) (engine.FunctionResult, error) {
		if calls.Add(1) == 1 {
			r.Body[0] = 'X'
			panic("secret host path")
		}
		return echo(ctx, r)
	}})
	if w := invoke(s, "first"); w.Code != 502 || bytes.Contains(w.Body.Bytes(), []byte("secret")) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := invoke(s, "fresh"); w.Code != 200 || w.Body.String() != "fresh" {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestResponseValidationAndLength(t *testing.T) {
	for _, status := range []int{200, 204, 205, 304} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newService(t, DefaultConfig(), &fakeRunner{call: func(context.Context, abi.Request) (engine.FunctionResult, error) {
				return engine.FunctionResult{Response: abi.Response{Status: status, Headers: []abi.Header{{Name: "Content-Length", Value: "999"}}}}, nil
			}})
			w := invoke(s, "")
			want := "0"
			if status == 204 || status == 304 {
				want = ""
			}
			if w.Header().Get("Content-Length") != want || w.Code != status {
				t.Fatal(w.Result())
			}
		})
	}
	s := newService(t, DefaultConfig(), &fakeRunner{call: func(context.Context, abi.Request) (engine.FunctionResult, error) {
		return engine.FunctionResult{Response: abi.Response{Status: 204, Body: []byte("illegal")}}, nil
	}})
	if w := invoke(s, ""); w.Code != 502 {
		t.Fatal(w.Code)
	}
}
func TestShutdownAndBoundedTelemetry(t *testing.T) {
	for i := 0; i < 10; i++ {
		c := DefaultConfig()
		c.TelemetryCapacity = 1
		f := &fakeRunner{call: echo}
		s := newService(t, c, f)
		for j := 0; j < 4; j++ {
			invoke(s, "")
		}
		if s.Snapshot().DroppedTelemetry != 3 {
			t.Fatal(s.Snapshot())
		}
		if e := s.Close(context.Background()); e != nil {
			t.Fatal(e)
		}
		if e := s.Close(context.Background()); e != nil {
			t.Fatal(e)
		}
		if !f.closed.Load() || s.Snapshot().Actors.Actors != 0 {
			t.Fatal("cleanup")
		}
		if invoke(s, "").Code != 503 {
			t.Fatal("admission open")
		}
	}
}
func TestShutdownDeadlineCancelsExecution(t *testing.T) {
	started := make(chan struct{})
	s := newService(t, DefaultConfig(), &fakeRunner{call: func(ctx context.Context, _ abi.Request) (engine.FunctionResult, error) {
		close(started)
		<-ctx.Done()
		return engine.FunctionResult{}, ctx.Err()
	}})
	done := make(chan struct{})
	go func() { invoke(s, ""); close(done) }()
	<-started
	ctx, c := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer c()
	if e := s.Close(ctx); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	<-done
	if e := s.Close(context.Background()); e != nil {
		t.Fatal(e)
	}
}
func TestRealHTTPRoundTrip(t *testing.T) {
	s := newService(t, DefaultConfig(), &fakeRunner{call: echo})
	server := httptest.NewServer(s)
	defer server.Close()
	r, e := http.Post(server.URL+"/invoke", "application/octet-stream", bytes.NewReader([]byte{0, 255, 1}))
	if e != nil {
		t.Fatal(e)
	}
	defer r.Body.Close()
	b, e := io.ReadAll(r.Body)
	if e != nil || !bytes.Equal(b, []byte{0, 255, 1}) {
		t.Fatal(b, e)
	}
	r, e = http.Head(server.URL + "/invoke")
	if e != nil {
		t.Fatal(e)
	}
	defer r.Body.Close()
	b, _ = io.ReadAll(r.Body)
	if len(b) != 0 || r.StatusCode != 405 {
		t.Fatal(r.StatusCode, b)
	}
}

// Hold a body reader after reservation so the queue can fill independently of
// total active capacity; this reproduces the post-read queue rejection branch.
type pausedBody struct{ start, release chan struct{} }

func (b *pausedBody) Read([]byte) (int, error) { close(b.start); <-b.release; return 0, io.EOF }
func (b *pausedBody) Close() error             { return nil }
func TestQueueFullAccountingAndStageTiming(t *testing.T) {
	c := DefaultConfig()
	c.Workers = 1
	c.Queue = 2
	c.TenantConcurrency = 3
	var calls atomic.Int32
	runner := &fakeRunner{call: func(ctx context.Context, r abi.Request) (engine.FunctionResult, error) {
		calls.Add(1)
		return echo(ctx, r)
	}}
	actors, err := actor.New(actor.Config{MaxActors: c.Workers, MaxWaiters: c.Workers, EventCapacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	root, cancel := context.WithCancel(context.Background())
	// Construct the same bounded service state as New, but delay scheduling the
	// dispatcher. This models its goroutine not receiving CPU yet. Every request
	// still acquires its reservation and queue ownership through ServeHTTP.
	s := &Service{config: c, runner: runner, actors: actors, wake: make(chan struct{}, c.Workers), root: root, cancel: cancel, drained: make(chan struct{}), events: make(chan Event, c.TelemetryCapacity)}
	pid, err := actors.Spawn(func() actor.Behavior {
		return actor.ReceiveFunc(func(_ context.Context, v any) (any, error) { w := v.(work); return runner.Invoke(w.ctx, w.request) })
	}, actor.Options{Mailbox: 1})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	var dispatchOnce, bodyOnce sync.Once
	startDispatch := func() { dispatchOnce.Do(func() { s.workers.Add(1); go s.worker(pid) }) }
	body := &pausedBody{make(chan struct{}), make(chan struct{})}
	releaseBody := func() { bodyOnce.Do(func() { close(body.release) }) }
	t.Cleanup(func() {
		releaseBody()
		startDispatch()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	rejected := make(chan int, 1)
	go func() {
		r := httptest.NewRequest("POST", "/invoke", nil)
		r.Body = body
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		rejected <- w.Code
	}()
	<-body.start // Third eventual enqueue already owns its reading reservation.
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, payload := range []string{"first", "second"} {
		go func(payload string) { responses <- invoke(s, payload) }(payload)
	}
	waitFor(t, func() bool { return s.Snapshot().QueueDepth == c.Queue })
	if st := s.Snapshot(); st.Active != 3 || st.Admitted != 2 || st.Offered != 3 || st.Running != 0 {
		t.Fatal(st)
	}
	s.mu.Lock()
	refs := []int{s.queue[0].refs, s.queue[1].refs}
	s.mu.Unlock()
	if refs[0] != 2 || refs[1] != 2 {
		t.Fatal("each queued request must own HTTP and queue references", refs)
	}
	releaseBody()
	if status := <-rejected; status != 503 {
		t.Fatal(status)
	}
	if st := s.Snapshot(); st.Active != 2 || st.QueueDepth != 2 || st.Admitted != 2 || st.Rejected != 1 {
		t.Fatal(st)
	}
	if calls.Load() != 0 {
		t.Fatal("dispatcher ran before release")
	}
	startDispatch()
	bodies := map[string]bool{}
	for i := 0; i < 2; i++ {
		w := <-responses
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		bodies[w.Body.String()] = true
	}
	if !bodies["first"] || !bodies["second"] {
		t.Fatal("request buffer ownership", bodies)
	}
	waitFor(t, func() bool { return s.Snapshot().Active == 0 })
	st := s.Snapshot()
	if st.Offered != 3 || st.Admitted != 2 || st.Rejected != 1 || st.Completed != 2 || st.QueueDepth != 0 || st.Running != 0 || calls.Load() != 2 {
		t.Fatal(st)
	}
	completed := 0
	for i := 0; i < 3; i++ {
		e := <-s.Events()
		if e.Queue+e.Run > e.Total+time.Millisecond {
			t.Fatal("overlapping stage timing", e)
		}
		if e.Terminal == "succeeded" {
			completed++
			if !e.Started || e.Queue <= 0 || e.Run <= 0 {
				t.Fatal("missing genuine queued execution timing", e)
			}
		}
	}
	if completed != 2 {
		t.Fatal("missing terminal events", completed)
	}
}

func TestRepeatedLifecycleGoroutines(t *testing.T) {
	baseline := runtime.NumGoroutine()
	for i := 0; i < 25; i++ {
		s, e := New(DefaultConfig(), &fakeRunner{call: echo})
		if e != nil {
			t.Fatal(e)
		}
		invoke(s, "buffer")
		if e := s.Close(context.Background()); e != nil {
			t.Fatal(e)
		}
		st := s.Snapshot()
		if st.Active != 0 || st.Running != 0 || st.Actors.Actors != 0 || st.Actors.Waiters != 0 {
			t.Fatal(st)
		}
	}
	waitFor(t, func() bool { return runtime.NumGoroutine() <= baseline+2 })
}
