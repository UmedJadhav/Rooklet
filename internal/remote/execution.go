package remote

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/actor"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/invocation"
	"rooklet.local/rooklet/internal/placement"
	"rooklet.local/rooklet/internal/usage"
)

type Binding struct {
	Tenant, Project, Endpoint, Release, Digest, CredentialHash string
	Generation                                                 uint64
}

func (s Snapshot) Binding() Binding {
	return Binding{s.Tenant, s.Project, s.Endpoint, s.Release, s.Digest, s.CredentialHash, s.Generation}
}

type Execute struct {
	InvocationID, AttemptID string
	Lease                   Lease
	Binding                 Binding
	Deadline, Remaining     int64
	Request                 abi.Request
}
type Request struct {
	Probe     *Probe `json:",omitempty"`
	Version   int
	Operation string
	Execute   *Execute
	Epoch     uint64
}
type Reply struct {
	Version   int
	State     State
	AttemptID string
	Lease     Lease
	Heartbeat *Heartbeat
	Response  *abi.Response
	Code      string
}

// Runner must return within the supplied context budget and release its resources.
// Worker retains actor waiters and capacity until it actually returns. Arbitrary
// native Go handlers cannot be forcibly stopped; the production adapter uses the
// Linux executor supervisor, which kills/reaps bounded tenant processes.
type Runner interface {
	Invoke(context.Context, string, executor.Request) (executor.Response, executor.Measurement, error)
}
type work struct {
	ctx     context.Context
	execute Execute
	conn    net.Conn
}
type outcome struct {
	state    State
	response *abi.Response
	code     string
}
type Worker struct {
	ProbeScope   *Binding // immutable trusted configuration; nil disables deployment probes
	ID           string
	Epoch        uint64
	Cache        *Cache
	runner       Runner
	actors       *actor.System
	pids         []actor.PID
	mu           sync.Mutex
	sequence     uint64
	draining     bool
	seen         map[string]int64
	active       int
	beforeStart  func()
	afterExecute func(net.Conn) // failure injection, only set by in-package tests
}

func NewWorker(id string, epoch uint64, cache *Cache, runner Runner, slots int) (*Worker, error) {
	if !validID(id) || epoch == 0 || cache == nil || runner == nil || slots < 1 || slots > 128 {
		return nil, ErrProtocol
	}
	system, e := actor.New(actor.Config{MaxActors: slots, MaxWaiters: slots, EventCapacity: slots * 2})
	if e != nil {
		return nil, e
	}
	w := &Worker{ID: id, Epoch: epoch, Cache: cache, runner: runner, actors: system, seen: map[string]int64{}}
	for i := 0; i < slots; i++ {
		pid, e := system.Spawn(func() actor.Behavior {
			return actor.ReceiveFunc(func(_ context.Context, v any) (any, error) { return w.execute(v.(work)), nil })
		}, actor.Options{Mailbox: 1, MaxRestarts: 3, RestartWindow: time.Minute, Backoff: 10 * time.Millisecond})
		if e != nil {
			system.Shutdown(context.Background())
			return nil, e
		}
		w.pids = append(w.pids, pid)
	}
	return w, nil
}
func (w *Worker) Close(ctx context.Context) error {
	w.mu.Lock()
	w.draining = true
	w.mu.Unlock()
	return w.actors.Shutdown(ctx)
}
func (w *Worker) heartbeat() Heartbeat {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sequence++
	pids := make([]actor.PID, 0, len(w.pids))
	for _, p := range w.pids {
		if current, e := w.actors.Current(p); e == nil {
			pids = append(pids, current)
		}
	}
	capacity := len(pids) - w.active
	if capacity < 0 {
		capacity = 0
	}
	return Heartbeat{w.ID, w.Epoch, w.sequence, w.draining, pids, capacity}
}
func (w *Worker) Handle(ctx context.Context, conn net.Conn) {
	var req Request
	if ReadFrame(conn, &req) != nil || req.Version != Version {
		return
	}
	if req.Operation == "probe" {
		code := "capacity_unavailable"
		if w.probe(ctx, req.Probe) == nil {
			code = "ready"
		}
		_ = WriteFrame(conn, Reply{Version: Version, Code: code})
		return
	}
	if req.Operation == "heartbeat" {
		h := w.heartbeat()
		_ = WriteFrame(conn, Reply{Version: Version, Heartbeat: &h})
		return
	}
	if req.Operation == "drain" {
		w.mu.Lock()
		if req.Epoch != w.Epoch {
			w.mu.Unlock()
			_ = WriteFrame(conn, Reply{Version: Version, Code: "stale_assignment"})
			return
		}
		w.draining = true
		w.mu.Unlock()
		h := w.heartbeat()
		_ = WriteFrame(conn, Reply{Version: Version, Heartbeat: &h})
		return
	}
	if req.Operation != "execute" || req.Execute == nil {
		return
	}
	in := *req.Execute
	reply := Reply{Version: Version, AttemptID: in.AttemptID, Lease: in.Lease, State: Rejected, Code: "stale_assignment"}
	if !validID(in.InvocationID) || !validID(in.AttemptID) || !validID(in.Lease.ID) || in.Lease.PID.Worker != w.ID || in.Lease.PID.Epoch != w.Epoch {
		WriteFrame(conn, reply)
		return
	}
	now := time.Now()
	budget, budgetErr := executionBudget(in, now)
	if budgetErr != nil {
		WriteFrame(conn, reply)
		return
	}
	ctx, cancel := context.WithDeadline(ctx, now.Add(budget))
	defer cancel()
	w.mu.Lock()
	for id, until := range w.seen {
		if until <= now.UnixNano() {
			delete(w.seen, id)
		}
	}
	if w.draining || w.active >= len(w.pids) || len(w.seen) >= 4096 {
		w.mu.Unlock()
		reply.Code = "capacity_unavailable"
		WriteFrame(conn, reply)
		return
	}
	// Keep dedup evidence through the original absolute deadline. A duplicate is
	// unknown even when the original completed: no result replay or second effect.
	if _, ok := w.seen[in.InvocationID]; ok {
		w.mu.Unlock()
		reply.State = Unknown
		reply.Code = "execution_outcome_unknown"
		WriteFrame(conn, reply)
		return
	}
	w.seen[in.InvocationID] = in.Deadline
	w.active++
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.active--; w.mu.Unlock() }()
	v, e := w.actors.Ask(context.Background(), in.Lease.PID.Actor, work{ctx, in, conn})
	if e != nil {
		if errors.Is(e, actor.ErrFull) || errors.Is(e, actor.ErrStale) || errors.Is(e, actor.ErrStopped) {
			reply.State = Rejected
		} else {
			reply.State = Unknown
		}
		WriteFrame(conn, reply)
		return
	}
	out := v.(outcome)
	reply.State = out.state
	reply.Code = out.code
	reply.Response = out.response
	WriteFrame(conn, reply)
}
func (w *Worker) execute(job work) outcome {
	in := job.execute
	now := time.Now()
	snapshot, e := w.Cache.Resolve(in.Binding, now)
	if e != nil || snapshot.Binding() != in.Binding || now.Add(ClockSkew).UnixNano() >= in.Lease.Expires || job.ctx.Err() != nil {
		return outcome{state: Rejected, code: "stale_assignment"}
	}
	// Credential expiry remains an execution cutoff through cold preparation.
	executionCtx, stopExecution := context.WithDeadline(job.ctx, time.Unix(0, snapshot.SecurityUntil).Add(-ClockSkew))
	defer stopExecution()
	job.ctx = executionCtx
	request := in.Request
	deadline, _ := job.ctx.Deadline()
	request.Metadata = abi.Metadata{InvocationID: in.InvocationID, DeadlineUnixMilli: deadline.UnixMilli()}
	if _, e = abi.EncodeRequest(request); e != nil {
		return outcome{state: Rejected, code: "request_invalid"}
	}
	if w.beforeStart != nil {
		w.beforeStart()
	}
	if job.ctx.Err() != nil {
		return outcome{state: Rejected, code: "stale_assignment"}
	}
	if WriteFrame(job.conn, Reply{Version: Version, AttemptID: in.AttemptID, Lease: in.Lease, State: Started}) != nil {
		return outcome{state: Rejected, code: "capacity_unavailable"}
	}
	response, _, e := w.runner.Invoke(job.ctx, snapshot.Tenant, executor.Request{Wasm: snapshot.Wasm, ArtifactDigest: snapshot.Digest, Request: request, Environment: snapshot.Environment})
	if w.afterExecute != nil {
		w.afterExecute(job.conn)
	}
	if e != nil {
		return outcome{state: Unknown, code: "execution_outcome_unknown"}
	}
	if response.Error != "" {
		state := GuestFailed
		if response.Error == "guest_timeout" {
			state = TimedOut
		}
		return outcome{state: state, code: string(invocation.ErrorCode(&invocation.Error{Code: invocation.Code(response.Error)}))}
	}
	if _, e = abi.EncodeResponse(response.Response); e != nil {
		return outcome{state: Unknown, code: "execution_outcome_unknown"}
	}
	return outcome{state: Succeeded, response: &response.Response}
}

type Accounting interface {
	Reserve(context.Context, usage.Meta) error
}
type Dispatcher struct {
	Accounting Accounting
	Registry   *Registry
	Journal    *Journal
	Cache      *Cache
	Clients    map[string]Client
	Placement  placement.Request
}

func (d *Dispatcher) Invoke(ctx context.Context, s Snapshot, request abi.Request) (abi.Response, Attempt, error) {
	a := Attempt{InvocationID: request.Metadata.InvocationID, State: Admitted}
	if a.InvocationID == "" {
		a.InvocationID, _ = invocation.NewID()
	}
	a.AttemptID, _ = invocation.NewID()
	m := usage.Meta{Tenant: s.Tenant, Project: s.Project, Endpoint: s.Endpoint, Release: s.Release, Invocation: a.InvocationID, Attempt: a.AttemptID, Region: d.Placement.Region, MemoryBytes: d.Placement.MemoryBytes}
	authority := d.Accounting
	if authority == nil {
		authority = d.Journal.Usage
	}
	if e := authority.Reserve(ctx, m); e != nil {
		return abi.Response{}, a, e
	}
	if e := d.Journal.AdmitMetered(ctx, a, m); e != nil {
		return abi.Response{}, a, e
	}
	transition := func(next State) error {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		e := d.Journal.Transition(cleanup, a.AttemptID, a.State, next)
		if e == nil {
			a.State = next
			if next == Started {
				a.DidStart = true
			}
		}
		return e
	}
	reject := func(e error) (abi.Response, Attempt, error) {
		if x := transition(Rejected); x != nil {
			return abi.Response{}, a, x
		}
		return abi.Response{}, a, e
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return reject(ErrProtocol)
	}
	latest, e := d.Cache.Resolve(s.Binding(), time.Now())
	if e != nil || latest.Binding() != s.Binding() {
		return reject(ErrStale)
	}
	requirement := d.Placement
	requirement.Tenant = s.Tenant
	if s.Home != "" {
		requirement.Region = s.Home
	}
	a.Lease, e = d.Registry.AssignFor(time.Now(), deadline, requirement)
	// Only pre-dispatch unavailability may choose an explicitly permitted region.
	// A failed Exchange is never replayed in another region.
	if e == ErrUnavailable && s.Failover != "" {
		requirement.Region = s.Failover
		a.Lease, e = d.Registry.AssignFor(time.Now(), deadline, requirement)
	}
	if e != nil {
		return reject(e)
	}
	defer func() {
		if a.State != Unknown && a.State != Dispatched && a.State != Started {
			d.Registry.Release(a.Lease)
		}
	}()
	client, ok := d.Clients[a.Lease.PID.Worker]
	if !ok {
		return reject(ErrUnavailable)
	}
	if e = transition(Dispatched); e != nil {
		return abi.Response{}, a, e
	}
	in := Execute{a.InvocationID, a.AttemptID, a.Lease, s.Binding(), deadline.UnixNano(), int64(time.Until(deadline)), request}
	var response abi.Response
	var terminalError error
	e = client.Exchange(ctx, Request{Version: Version, Operation: "execute", Execute: &in}, func(conn net.Conn) error {
		for i := 0; i < 2; i++ {
			var reply Reply
			if e := ReadFrame(conn, &reply); e != nil {
				return e
			}
			if reply.Version != Version || reply.AttemptID != a.AttemptID || reply.Lease != a.Lease {
				return ErrProtocol
			}
			if reply.State == Started && a.State == Dispatched {
				if e := transition(Started); e != nil {
					return e
				}
				continue
			}
			if reply.State == Rejected && a.State == Dispatched {
				terminalError = ErrStale
				return transition(Rejected)
			}
			if reply.State == Unknown {
				return ErrUnknown
			}
			if a.State != Started || !d.Registry.Current(a.Lease, time.Now()) {
				return ErrStale
			}
			// Route changes affect new admissions only. This attempt already owns an
			// immutable release, exact lease and deadline. Keep credential expiry
			// bounded without discarding a valid result during publish/rollback.
			if time.Now().Add(ClockSkew).UnixNano() >= s.SecurityUntil {
				return ErrStale
			}
			if reply.State == Succeeded {
				if reply.Response == nil {
					return ErrProtocol
				}
				if _, e := abi.EncodeResponse(*reply.Response); e != nil {
					return e
				}
				response = *reply.Response
			} else if reply.State == GuestFailed || reply.State == TimedOut {
				terminalError = &invocation.Error{Code: invocation.Code(reply.Code)}
			} else {
				return ErrProtocol
			}
			return transition(reply.State)
		}
		return ErrProtocol
	})
	if e != nil {
		_ = transition(Unknown)
		return abi.Response{}, a, ErrUnknown
	}
	return response, a, terminalError
}

// Poll is a safe read with bounded retries. Responses must name the statically
// configured worker; certificate identity alone never selects a different member.
func (d *Dispatcher) Poll(ctx context.Context, id string) error {
	client, ok := d.Clients[id]
	if !ok {
		return ErrProtocol
	}
	var last error
	for i := 0; i < 3; i++ {
		var reply Reply
		last = client.Exchange(ctx, Request{Version: Version, Operation: "heartbeat"}, func(conn net.Conn) error { return ReadFrame(conn, &reply) })
		if last == nil {
			if reply.Version != Version || reply.Heartbeat == nil || reply.Heartbeat.Worker != id {
				return ErrProtocol
			}
			return d.Registry.Apply(ctx, *reply.Heartbeat, time.Now())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return last
}

func (d *Dispatcher) Health(now time.Time) []WorkerHealth { return d.Registry.Health(now) }
