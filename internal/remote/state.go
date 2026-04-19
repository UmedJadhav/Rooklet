package remote

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/internal/usage"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
	"rooklet.local/rooklet/internal/actor"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/invocation"
	"rooklet.local/rooklet/internal/placement"
)

// HoldEpoch holds an exclusive process-lifetime lock and fsyncs the next epoch
// before a worker can listen. Never restore/clone this directory for the same ID.
func HoldEpoch(path string) (uint64, func(), error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return 0, nil, e
	}
	fail := func(err error) (uint64, func(), error) { f.Close(); return 0, nil, err }
	if e = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		return fail(e)
	}
	b := make([]byte, 32)
	n, e := f.Read(b)
	if e != nil && e != io.EOF {
		return fail(e)
	}
	var epoch uint64
	if n > 0 {
		epoch, e = strconv.ParseUint(strings.TrimSpace(string(b[:n])), 10, 64)
		if e != nil {
			return fail(e)
		}
	}
	if epoch == ^uint64(0) {
		return fail(ErrStale)
	}
	epoch++
	if _, e = f.WriteAt([]byte(fmt.Sprintf("%020d\n", epoch)), 0); e != nil {
		return fail(e)
	}
	if e = f.Sync(); e != nil {
		return fail(e)
	}
	directory, e := os.Open(filepath.Dir(path))
	if e != nil {
		return fail(e)
	}
	if e = directory.Sync(); e != nil {
		directory.Close()
		return fail(e)
	}
	directory.Close()
	return epoch, func() { f.Close() }, nil
}

type PID struct {
	Worker string
	Epoch  uint64
	Actor  actor.PID
}
type Heartbeat struct {
	Worker          string
	Epoch, Sequence uint64
	Draining        bool
	PIDs            []actor.PID
	Capacity        int
}
type Lease struct {
	ID      string
	PID     PID
	Expires int64
}
type member struct {
	heartbeat Heartbeat
	expires   time.Time
	next      int
}

// reservation is gateway-owned admission state. Byte ownership is fixed when
// the lease is granted; later heartbeats cannot replace it with a slot estimate.
// It is intentionally local memory state, not a claim of durable lease storage.
type reservation struct {
	lease       Lease
	memoryBytes int64
}

type Registry struct {
	mu           sync.Mutex
	db           *sql.DB
	order        []string
	members      map[string]*member
	next         int
	ttl          time.Duration
	policy       placement.Policy
	candidates   map[string]placement.Candidate
	reservations map[string]reservation
}

// NewRegistry durably fences known worker epochs and sequences, including across
// gateway restart. Static membership bounds both database and in-memory state.
func NewRegistry(path string, ids []string, ttl time.Duration) (*Registry, error) {
	if len(ids) < 1 || len(ids) > 64 || ttl <= 0 || ttl > time.Minute {
		return nil, ErrProtocol
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if _, e = db.Exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; CREATE TABLE IF NOT EXISTS workers(id TEXT PRIMARY KEY, epoch INTEGER NOT NULL, sequence INTEGER NOT NULL, draining INTEGER NOT NULL)"); e != nil {
		db.Close()
		return nil, e
	}
	r := &Registry{db: db, order: append([]string(nil), ids...), members: map[string]*member{}, ttl: ttl}
	for _, id := range ids {
		if !validID(id) || r.members[id] != nil {
			db.Close()
			return nil, ErrProtocol
		}
		r.members[id] = &member{}
	}

	if _, e = db.Exec("CREATE TABLE IF NOT EXISTS membership(singleton INTEGER PRIMARY KEY CHECK(singleton=1), ids TEXT NOT NULL)"); e != nil {
		db.Close()
		return nil, e
	}
	configured := strings.Join(ids, ",")
	if _, e = db.Exec("INSERT INTO membership VALUES(1,?) ON CONFLICT DO NOTHING", configured); e != nil {
		db.Close()
		return nil, e
	}
	var saved string
	if e = db.QueryRow("SELECT ids FROM membership WHERE singleton=1").Scan(&saved); e != nil || saved != configured {
		db.Close()
		return nil, ErrStale
	}
	return r, nil
}
func (r *Registry) Close() error { return r.db.Close() }
func (r *Registry) Apply(ctx context.Context, h Heartbeat, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[h.Worker]
	if m == nil || h.Epoch == 0 || h.Epoch > 1<<62 || h.Sequence == 0 || h.Sequence > 1<<62 || h.Capacity < 0 || len(h.PIDs) < 1 || len(h.PIDs) > 128 || h.Capacity > len(h.PIDs) {
		return ErrProtocol
	}
	seen := map[actor.PID]bool{}
	for _, p := range h.PIDs {
		if p.System == 0 || p.ID == 0 || p.Generation == 0 || seen[p] {
			return ErrProtocol
		}
		seen[p] = true
	}
	result, e := r.db.ExecContext(ctx, `INSERT INTO workers VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET epoch=excluded.epoch,sequence=excluded.sequence,draining=excluded.draining WHERE excluded.epoch>workers.epoch OR (excluded.epoch=workers.epoch AND excluded.sequence>workers.sequence AND (workers.draining=0 OR excluded.draining=1))`, h.Worker, h.Epoch, h.Sequence, h.Draining)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrStale
	}
	h.PIDs = append([]actor.PID(nil), h.PIDs...)
	m.heartbeat = h
	m.expires = now.Add(r.ttl)
	return nil
}

// ConfigurePlacement installs trusted static region/tenant/runtime limits before serving.
func (r *Registry) ConfigurePlacement(policy placement.Policy, candidates []placement.Candidate) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.candidates != nil || len(candidates) != len(r.order) || (policy != placement.RoundRobin && policy != placement.LeastLoaded && policy != placement.CapacityAware) {
		return ErrProtocol
	}
	entries := make(map[string]placement.Candidate, len(candidates))
	for _, c := range candidates {
		if r.members[c.ID] == nil || entries[c.ID].ID != "" || c.Tenant == "" || c.Region == "" || c.Runtime == "" || c.Slots < 1 || c.Slots > 128 || c.MemoryPerSlot < 1 || c.MemoryAvailable < c.MemoryPerSlot {
			return ErrProtocol
		}
		entries[c.ID] = c
	}
	r.policy = policy
	r.candidates = entries
	r.reservations = make(map[string]reservation)
	return nil
}
func (r *Registry) Assign(now, deadline time.Time) (Lease, error) {
	return r.AssignFor(now, deadline, placement.Request{})
}
func (r *Registry) AssignFor(now, deadline time.Time, request placement.Request) (Lease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !now.Before(deadline) {
		return Lease{}, ErrUnavailable
	}
	index := -1
	if r.candidates != nil {
		active := make(map[string]int, len(r.order))
		remaining := make(map[string]int64, len(r.order))
		for id, candidate := range r.candidates {
			remaining[id] = candidate.MemoryAvailable
		}
		for id, held := range r.reservations {
			l := held.lease
			if now.UnixNano() >= l.Expires {
				delete(r.reservations, id)
			} else {
				active[l.PID.Worker]++
				// Saturating subtraction never constructs an overflowing sum.
				remaining[l.PID.Worker] -= min(remaining[l.PID.Worker], held.memoryBytes)
			}
		}
		candidates := make([]placement.Candidate, 0, len(r.order))
		for _, id := range r.order {
			m := r.members[id]
			c := r.candidates[id]
			h := m.heartbeat
			c.Epoch = h.Epoch
			c.HealthyUntil = m.expires
			c.Draining = h.Draining
			c.Slots = min(c.Slots, len(h.PIDs))
			observed := len(h.PIDs) - h.Capacity
			c.Active = max(active[id], observed)
			c.MemoryAvailable = remaining[id]
			// A heartbeat only reports counts. Local leases retain their exact
			// byte debit even if the heartbeat reports fewer active slots. Any
			// additional observed slots consume the configured slot minimum.
			additional := int64(max(0, observed-active[id]))
			if additional > 0 {
				if c.MemoryPerSlot > c.MemoryAvailable/additional {
					c.MemoryAvailable = 0
				} else {
					c.MemoryAvailable -= additional * c.MemoryPerSlot
				}
			}
			candidates = append(candidates, c)
		}
		var e error
		index, e = placement.Choose(r.policy, candidates, request, now, uint64(r.next))
		if e != nil {
			return Lease{}, ErrUnavailable
		}
	} else {
		for i := 0; i < len(r.order); i++ {
			j := (r.next + i) % len(r.order)
			m := r.members[r.order[j]]
			if !m.heartbeat.Draining && m.heartbeat.Capacity > 0 && now.Before(m.expires) {
				index = j
				break
			}
		}
	}
	if index < 0 {
		return Lease{}, ErrUnavailable
	}
	m := r.members[r.order[index]]
	h := m.heartbeat
	// Heartbeat freshness gates new placement, not outstanding work ownership.
	// Unknown work retains its exact debit through bounded retirement.
	expires := now.Add(executor.InvocationLimit)
	if deadline.Before(expires) {
		expires = deadline
	}
	expires = expires.Add(ReservationCleanup)
	id, e := invocation.NewID()
	if e != nil {
		return Lease{}, e
	}
	p := h.PIDs[m.next%len(h.PIDs)]
	m.next++
	r.next = (index + 1) % len(r.order)
	lease := Lease{id, PID{h.Worker, h.Epoch, p}, expires.UnixNano()}
	if r.reservations != nil {
		r.reservations[id] = reservation{lease: lease, memoryBytes: max(request.MemoryBytes, r.candidates[h.Worker].MemoryPerSlot)}
	}
	return lease, nil
}

// Release frees only the exact gateway reservation; unknown execution retains it
// until lease expiry rather than inventing available capacity.
func (r *Registry) Release(l Lease) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if saved, ok := r.reservations[l.ID]; ok && saved.lease == l {
		delete(r.reservations, l.ID)
	}
}
func (r *Registry) Current(l Lease, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[l.PID.Worker]
	if m == nil || m.heartbeat.Epoch != l.PID.Epoch || !now.Before(m.expires) || now.UnixNano() >= l.Expires {
		return false
	}
	for _, p := range m.heartbeat.PIDs {
		if p == l.PID.Actor {
			return true
		}
	}
	return false
}
func validID(v string) bool {
	if len(v) < 1 || len(v) > 128 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

type State string

const (
	Admitted    State = "admitted"
	Dispatched  State = "dispatched"
	Started     State = "started"
	Succeeded   State = "succeeded"
	GuestFailed State = "guest_failed"
	TimedOut    State = "timed_out"
	Rejected    State = "rejected"
	Unknown     State = "outcome_unknown"
)

type Attempt struct {
	InvocationID, AttemptID string
	Lease                   Lease
	State                   State
	DidStart, Delivered     bool
}

// Journal survives gateway restart: every unfinished dispatched attempt becomes
// unknown. Admission is rejected when retained evidence reaches the configured
// ceiling; retention/export is an operator task, never silent evidence eviction.
type Journal struct {
	Usage *usage.Store
	mu    sync.Mutex
	db    *sql.DB
	limit int
}

func OpenJournal(path string, limit int) (*Journal, error) {
	if limit < 1 || limit > 100000 {
		return nil, ErrProtocol
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; CREATE TABLE IF NOT EXISTS invocation_rate(singleton INTEGER PRIMARY KEY CHECK(singleton=1), tenant TEXT NOT NULL, window INTEGER NOT NULL, used INTEGER NOT NULL); CREATE TABLE IF NOT EXISTS attempts(invocation TEXT PRIMARY KEY, attempt TEXT UNIQUE, state TEXT, started INTEGER, delivered INTEGER); UPDATE attempts SET state='outcome_unknown' WHERE state IN ('dispatched','started'); UPDATE attempts SET state='rejected' WHERE state='admitted';`)
	if e != nil {
		db.Close()
		return nil, e
	}
	u, e := usage.Init(db)
	if e == nil {
		e = u.Recover(context.Background())
	}
	if e != nil {
		db.Close()
		return nil, e
	}
	return &Journal{db: db, limit: limit, Usage: u}, nil
}
func (j *Journal) Close() error                               { return j.db.Close() }
func (j *Journal) Admit(ctx context.Context, a Attempt) error { return j.admit(ctx, a, nil) }
func (j *Journal) AdmitMetered(ctx context.Context, a Attempt, m usage.Meta) error {
	return j.admit(ctx, a, &m)
}
func (j *Journal) admit(ctx context.Context, a Attempt, m *usage.Meta) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !validID(a.InvocationID) || !validID(a.AttemptID) {
		return ErrProtocol
	}
	var count int
	if e := j.db.QueryRowContext(ctx, "SELECT count(*) FROM attempts").Scan(&count); e != nil {
		return e
	}
	if count >= j.limit {
		return ErrUnavailable
	}
	tx, e := j.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "INSERT INTO attempts VALUES(?,?,'admitted',0,0)", a.InvocationID, a.AttemptID); e != nil {
		return e
	}
	if m != nil {
		if e = j.Usage.AdmitTx(ctx, tx, *m); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (j *Journal) Transition(ctx context.Context, id string, from, to State) error {
	legal := from == Admitted && (to == Dispatched || to == Rejected) || from == Dispatched && (to == Started || to == Rejected || to == Unknown) || from == Started && (to == Succeeded || to == GuestFailed || to == TimedOut || to == Unknown)
	if !legal {
		return ErrProtocol
	}
	tx, e := j.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	r, e := tx.ExecContext(ctx, "UPDATE attempts SET state=?,started=CASE WHEN ?='started' THEN 1 ELSE started END WHERE attempt=? AND state=?", to, to, id, from)
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrStale
	}
	var invocation string
	if e = tx.QueryRowContext(ctx, "SELECT invocation FROM attempts WHERE attempt=?", id).Scan(&invocation); e != nil {
		return e
	}
	if e = j.Usage.TransitionTx(ctx, tx, invocation, string(to)); e != nil {
		return e
	}
	return tx.Commit()
}
func (j *Journal) Get(ctx context.Context, id string) (Attempt, error) {
	var a Attempt
	e := j.db.QueryRowContext(ctx, "SELECT invocation,attempt,state,started,delivered FROM attempts WHERE attempt=?", id).Scan(&a.InvocationID, &a.AttemptID, &a.State, &a.DidStart, &a.Delivered)
	return a, e
}
func (j *Journal) Delivered(ctx context.Context, id string) error {
	_, e := j.db.ExecContext(ctx, "UPDATE attempts SET delivered=1 WHERE attempt=? AND state='succeeded'", id)
	return e
}

// InvocationRate is the independent tenant fixed-window quota inherited from
// Phase 6. It counts authorized requests, including later rejection or failure.
const InvocationRate = 120

var ErrRateLimit = errors.New("tenant_quota_exceeded")

// AdmitTenant durably debits one request before parsing/dispatch. The single
// gateway profile retains exactly one tenant row and never resets on restart or
// clock rollback. It remains enforceable without control-plane connectivity;
// storage failure fails closed. It is independent of snapshot/control rate limits.
func (j *Journal) AdmitTenant(ctx context.Context, tenant string, now time.Time) error {
	if !validID(tenant) {
		return ErrProtocol
	}
	result, err := j.db.ExecContext(ctx, `INSERT INTO invocation_rate VALUES(1,?,?,1)
 ON CONFLICT(singleton) DO UPDATE SET window=excluded.window,
 used=CASE WHEN excluded.window>invocation_rate.window THEN 1 ELSE invocation_rate.used+1 END
 WHERE invocation_rate.tenant=excluded.tenant AND
 (excluded.window>invocation_rate.window OR (excluded.window=invocation_rate.window AND invocation_rate.used<?))`, tenant, now.Unix()/60, InvocationRate)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrRateLimit
	}
	return nil
}

// WorkerHealth is observational only. It cannot reserve capacity or actuate a
// policy; exact reservations remain private to AssignFor/Release.
type WorkerHealth struct {
	Worker            string
	Epoch             uint64
	Healthy, Draining bool
	Available         int
}

func (r *Registry) Health(now time.Time) []WorkerHealth {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]WorkerHealth, 0, len(r.order))
	for _, id := range r.order {
		m := r.members[id]
		out = append(out, WorkerHealth{Worker: id, Epoch: m.heartbeat.Epoch, Healthy: now.Before(m.expires), Draining: m.heartbeat.Draining, Available: m.heartbeat.Capacity})
	}
	return out
}
