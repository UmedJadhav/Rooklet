// Package usage records unsampled durable lifecycle evidence and mock charges.
package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const Tariff = "poc-count-v1"

var ErrLimit = errors.New("usage_admission_limited")
var ErrConflict = errors.New("usage_event_conflict")

type Meta struct {
	Tenant, Project, Endpoint, Release, Invocation, Attempt, Region string
	MemoryBytes                                                     int64
	Preview                                                         bool
}
type Event struct {
	Meta
	ID, Phase, Tariff string
	At                int64
	WallMicros        *int64
}
type Store struct{ DB *sql.DB }

// Init shares the owner's SQLite connection so source transitions and outbox
// intent commit together. Only the owner closes the database.
func Init(db *sql.DB) (*Store, error) {
	_, e := db.Exec(`CREATE TABLE IF NOT EXISTS usage_sources(invocation TEXT PRIMARY KEY, meta BLOB NOT NULL, phase TEXT NOT NULL, admitted INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS usage_outbox(seq INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT UNIQUE NOT NULL,data BLOB NOT NULL,delivered INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS usage_ledger(seq INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT UNIQUE NOT NULL,data BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS usage_charges(tenant TEXT NOT NULL,project TEXT NOT NULL,invocation TEXT NOT NULL,unit TEXT NOT NULL,event TEXT NOT NULL,amount INTEGER NOT NULL,PRIMARY KEY(tenant,project,invocation,unit));
 CREATE TABLE IF NOT EXISTS usage_reservations(invocation TEXT PRIMARY KEY,meta BLOB NOT NULL,tenant TEXT NOT NULL,project TEXT NOT NULL,release TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'reserved');
 CREATE TABLE IF NOT EXISTS usage_budgets(tenant TEXT NOT NULL,project TEXT NOT NULL,release TEXT NOT NULL,cap INTEGER NOT NULL,PRIMARY KEY(tenant,project,release));
 CREATE TABLE IF NOT EXISTS usage_switch(id INTEGER PRIMARY KEY CHECK(id=1), stopped INTEGER NOT NULL); INSERT OR IGNORE INTO usage_switch VALUES(1,0);
 CREATE TABLE IF NOT EXISTS usage_entitlements(tenant TEXT PRIMARY KEY, until INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS usage_removed(tenant TEXT PRIMARY KEY);`)
	return &Store{db}, e
}
func valid(m Meta) bool {
	return m.Tenant != "" && m.Project != "" && m.Release != "" && m.Invocation != "" && m.Attempt != "" && len(m.Invocation) <= 128 && len(m.Attempt) <= 128 && len(m.Tenant) <= 128 && len(m.Project) <= 128 && len(m.Release) <= 128
}
func terminal(phase string) bool {
	switch phase {
	case "succeeded", "guest_failed", "timed_out", "rejected", "outcome_unknown", "preview":
		return true
	}
	return false
}

// Reserve debits a conservative worst-case count. Unknown outcomes retain their
// reservation. There is no offline budget multiplication across gateways.
func (s *Store) Reserve(ctx context.Context, m Meta) error {
	if !valid(m) {
		return ErrConflict
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var blocked int
	if e = tx.QueryRowContext(ctx, "SELECT stopped+(SELECT count(*) FROM usage_removed WHERE tenant=?)+(SELECT count(*) FROM usage_entitlements WHERE tenant=? AND until>0 AND until<=?) FROM usage_switch WHERE id=1", m.Tenant, m.Tenant, time.Now().Unix()).Scan(&blocked); e != nil {
		return e
	}
	if blocked > 0 {
		return ErrLimit
	}
	data, _ := json.Marshal(m)
	var old []byte
	e = tx.QueryRowContext(ctx, "SELECT meta FROM usage_reservations WHERE invocation=?", m.Invocation).Scan(&old)
	if e == nil {
		if string(old) != string(data) {
			return ErrConflict
		}
		return nil
	}
	if e != sql.ErrNoRows {
		return e
	}
	var retained int
	if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM usage_reservations WHERE tenant=?", m.Tenant).Scan(&retained); e != nil {
		return e
	}
	if retained >= 100000 {
		return ErrLimit
	}
	if !m.Preview {
		for _, scope := range []struct {
			project, release string
			def              int64
		}{{"", "", 10000}, {m.Project, m.Release, 1000}} {
			var cap int64
			e = tx.QueryRowContext(ctx, "SELECT cap FROM usage_budgets WHERE tenant=? AND project=? AND release=?", m.Tenant, scope.project, scope.release).Scan(&cap)
			if e == sql.ErrNoRows {
				cap = scope.def
			} else if e != nil {
				return e
			}
			var used int64
			e = tx.QueryRowContext(ctx, "SELECT count(*) FROM usage_reservations WHERE tenant=? AND (?='' OR (project=? AND release=?)) AND json_extract(meta,'$.Preview')=0 AND state IN ('reserved','succeeded','outcome_unknown')", m.Tenant, scope.project, scope.project, scope.release).Scan(&used)
			if e != nil {
				return e
			}
			if used >= cap {
				return ErrLimit
			}
		}
	}
	_, e = tx.ExecContext(ctx, "INSERT INTO usage_reservations(invocation,meta,tenant,project,release) VALUES(?,?,?,?,?)", m.Invocation, data, m.Tenant, m.Project, m.Release)
	if e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) AdmitTx(ctx context.Context, tx *sql.Tx, m Meta) error {
	if !valid(m) {
		return ErrConflict
	}
	var n int
	if e := tx.QueryRowContext(ctx, "SELECT count(*) FROM usage_outbox WHERE delivered=0").Scan(&n); e != nil {
		return e
	}
	if n >= 10000 {
		return ErrLimit
	}
	data, _ := json.Marshal(m)
	now := time.Now().UnixMicro()
	if _, e := tx.ExecContext(ctx, "INSERT INTO usage_sources VALUES(?,?,'admitted',?)", m.Invocation, data, now); e != nil {
		return e
	}
	return stage(ctx, tx, Event{Meta: m, ID: m.Attempt + "/admitted", Phase: "admitted", Tariff: Tariff, At: now})
}
func stage(ctx context.Context, tx *sql.Tx, event Event) error {
	data, _ := json.Marshal(event)
	_, e := tx.ExecContext(ctx, "INSERT INTO usage_outbox(id,data) VALUES(?,?)", event.ID, data)
	return e
}
func (s *Store) TransitionTx(ctx context.Context, tx *sql.Tx, invocation, phase string) error {
	var data []byte
	var admitted int64
	var previous string
	e := tx.QueryRowContext(ctx, "SELECT meta,phase,admitted FROM usage_sources WHERE invocation=?", invocation).Scan(&data, &previous, &admitted)
	if e == sql.ErrNoRows {
		return nil
	}
	if e != nil {
		return e
	}
	if terminal(previous) {
		return ErrConflict
	}
	var m Meta
	if e = json.Unmarshal(data, &m); e != nil {
		return e
	}
	now := time.Now().UnixMicro()
	event := Event{Meta: m, ID: m.Attempt + "/" + phase, Phase: phase, Tariff: Tariff, At: now}
	// Admission-to-terminal wall includes queue/prepare/transport, never billed.
	if terminal(phase) && phase != "outcome_unknown" {
		wall := now - admitted
		if wall >= 0 {
			event.WallMicros = &wall
		}
	}
	if _, e = tx.ExecContext(ctx, "UPDATE usage_sources SET phase=? WHERE invocation=?", phase, invocation); e != nil {
		return e
	}
	return stage(ctx, tx, event)
}
func (s *Store) Start(ctx context.Context, m Meta) error {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = s.AdmitTx(ctx, tx, m); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) Transition(ctx context.Context, id, phase string) error {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = s.TransitionTx(ctx, tx, id, phase); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) Recover(ctx context.Context) error {
	rows, e := s.DB.QueryContext(ctx, "SELECT invocation FROM usage_sources WHERE phase NOT IN ('succeeded','guest_failed','timed_out','rejected','outcome_unknown','preview')")
	if e != nil {
		return e
	}
	var ids []string
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		ids = append(ids, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, id := range ids {
		if e = s.Transition(ctx, id, "outcome_unknown"); e != nil {
			return e
		}
	}
	return nil
}
func (s *Store) Pending(ctx context.Context) ([]Event, error) {
	rows, e := s.DB.QueryContext(ctx, "SELECT data FROM usage_outbox WHERE delivered=0 ORDER BY seq LIMIT 100")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var data []byte
		if e = rows.Scan(&data); e != nil {
			return nil, e
		}
		var v Event
		if e = json.Unmarshal(data, &v); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) Ack(ctx context.Context, id string) error {
	_, e := s.DB.ExecContext(ctx, "UPDATE usage_outbox SET delivered=1 WHERE id=?", id)
	return e
}

// Ingest is append-only, verifies admission binding and deduplicates exact events.
func (s *Store) Ingest(ctx context.Context, v Event) error {
	if !valid(v.Meta) || v.ID != v.Attempt+"/"+v.Phase || v.Tariff != Tariff || v.At <= 0 || (!terminal(v.Phase) && v.Phase != "admitted" && v.Phase != "started" && v.Phase != "dispatched") {
		return ErrConflict
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	data, _ := json.Marshal(v)
	var old []byte
	e = tx.QueryRowContext(ctx, "SELECT data FROM usage_ledger WHERE id=?", v.ID).Scan(&old)
	if e == nil {
		if string(old) != string(data) {
			return ErrConflict
		}
		return nil
	}
	if e != sql.ErrNoRows {
		return e
	}
	var meta []byte
	e = tx.QueryRowContext(ctx, "SELECT meta FROM usage_reservations WHERE invocation=?", v.Invocation).Scan(&meta)
	if e != nil {
		return e
	}
	expected, _ := json.Marshal(v.Meta)
	if string(meta) != string(expected) {
		return ErrConflict
	}
	if terminal(v.Phase) {
		var prior int
		if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM usage_ledger WHERE json_extract(data,'$.Invocation')=? AND json_extract(data,'$.Phase') IN ('succeeded','guest_failed','timed_out','rejected','outcome_unknown','preview')", v.Invocation).Scan(&prior); e != nil {
			return e
		}
		if prior > 0 {
			return ErrConflict
		}
		if _, e = tx.ExecContext(ctx, "UPDATE usage_reservations SET state=? WHERE invocation=?", v.Phase, v.Invocation); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO usage_ledger(id,data) VALUES(?,?)", v.ID, data); e != nil {
		return e
	}
	if v.Phase == "succeeded" && !v.Preview {
		if _, e = tx.ExecContext(ctx, "INSERT INTO usage_charges VALUES(?,?,?,'completed_invocation',?,1) ON CONFLICT DO NOTHING", v.Tenant, v.Project, v.Invocation, v.ID); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Store) Flush(ctx context.Context) error {
	events, e := s.Pending(ctx)
	if e != nil {
		return e
	}
	for _, v := range events {
		if e = s.Ingest(ctx, v); e != nil {
			return e
		}
		if e = s.Ack(ctx, v.ID); e != nil {
			return e
		}
	}
	return nil
}

type Report struct {
	Tariff                                                           string
	Admitted, Started, Terminal, Metered, Unknown, Reserved, Pending int64
	Events                                                           []Event
	Next                                                             int64
	WallPolicy                                                       string
}

func (s *Store) Report(ctx context.Context, tenant, project string, after int64) (Report, error) {
	r := Report{Tariff: Tariff, Events: []Event{}, WallPolicy: "nullable admission-to-terminal wall microseconds; includes preparation/transport; not CPU or billed time"}
	rows, e := s.DB.QueryContext(ctx, "SELECT seq,data FROM usage_ledger WHERE seq>? AND json_extract(data,'$.Tenant')=? AND json_extract(data,'$.Project')=? ORDER BY seq LIMIT 100", after, tenant, project)
	if e != nil {
		return r, e
	}
	for rows.Next() {
		var b []byte
		if e = rows.Scan(&r.Next, &b); e != nil {
			rows.Close()
			return r, e
		}
		var v Event
		if e = json.Unmarshal(b, &v); e != nil {
			rows.Close()
			return r, e
		}
		r.Events = append(r.Events, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return r, e
	}
	for _, q := range []struct {
		dst   *int64
		query string
	}{{&r.Admitted, "phase='admitted'"}, {&r.Started, "phase='started'"}, {&r.Terminal, "phase IN ('succeeded','guest_failed','timed_out','rejected','outcome_unknown','preview')"}, {&r.Unknown, "phase='outcome_unknown'"}} {
		e = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT json_extract(data,'$.Phase') phase FROM usage_ledger WHERE json_extract(data,'$.Tenant')=? AND json_extract(data,'$.Project')=?) WHERE "+q.query, tenant, project).Scan(q.dst)
		if e != nil {
			return r, e
		}
	}
	if e = s.DB.QueryRowContext(ctx, "SELECT coalesce(sum(amount),0) FROM usage_charges WHERE tenant=? AND project=?", tenant, project).Scan(&r.Metered); e != nil {
		return r, e
	}
	if e = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM usage_reservations WHERE tenant=? AND project=? AND state='reserved'", tenant, project).Scan(&r.Reserved); e != nil {
		return r, e
	}
	e = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM usage_outbox WHERE delivered=0 AND json_extract(data,'$.Tenant')=? AND json_extract(data,'$.Project')=?", tenant, project).Scan(&r.Pending)
	return r, e
}
func (s *Store) SetCap(ctx context.Context, tenant, project, release string, cap int64) error {
	if cap < 0 || cap > 1000000 {
		return ErrLimit
	}
	_, e := s.DB.ExecContext(ctx, "INSERT INTO usage_budgets VALUES(?,?,?,?) ON CONFLICT(tenant,project,release) DO UPDATE SET cap=excluded.cap", tenant, project, release, cap)
	return e
}
func (s *Store) Stop(ctx context.Context, stopped bool) error {
	_, e := s.DB.ExecContext(ctx, "UPDATE usage_switch SET stopped=?", stopped)
	return e
}
func (s *Store) Remove(ctx context.Context, tenant string) error {
	_, e := s.DB.ExecContext(ctx, "INSERT OR IGNORE INTO usage_removed VALUES(?)", tenant)
	return e
}
func (s *Store) String() string { return fmt.Sprintf("usage(%s)", Tariff) }

type Budget struct {
	Project, Release string
	Cap, Used        int64
	Alert            bool
}

func (s *Store) Budgets(ctx context.Context, tenant string) ([]Budget, error) {
	out := []Budget{{Cap: 10000}}
	rows, e := s.DB.QueryContext(ctx, "SELECT project,release,cap FROM usage_budgets WHERE tenant=? UNION SELECT r.project,r.release,coalesce(b.cap,1000) FROM usage_reservations r LEFT JOIN usage_budgets b ON b.tenant=r.tenant AND b.project=r.project AND b.release=r.release WHERE r.tenant=? GROUP BY r.project,r.release ORDER BY project,release", tenant, tenant)
	if e != nil {
		return nil, e
	}
	for rows.Next() {
		var b Budget
		if e = rows.Scan(&b.Project, &b.Release, &b.Cap); e != nil {
			rows.Close()
			return nil, e
		}
		if b.Project == "" {
			out[0] = b
		} else {
			out = append(out, b)
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	for i := range out {
		b := &out[i]
		if e = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM usage_reservations WHERE tenant=? AND (?='' OR (project=? AND release=?)) AND json_extract(meta,'$.Preview')=0 AND state IN ('reserved','succeeded','outcome_unknown')", tenant, b.Project, b.Project, b.Release).Scan(&b.Used); e != nil {
			return nil, e
		}
		b.Alert = b.Used*10 >= b.Cap*8
	}
	return out, nil
}
