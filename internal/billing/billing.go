// Package billing is an explicit deterministic payment simulator, never a payment processor.
package billing

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

var ErrInvalid = errors.New("invalid_mock_payment")

type Store struct {
	DB  *sql.DB
	key []byte
	Now func() time.Time
}
type Event struct {
	ID, Tenant, Kind     string
	Sequence, Amount, At int64
}
type Invoice struct {
	Simulated                                       bool
	Tariff, Unit, State                             string
	Charges, Credits, Due, GraceUntil, LastSequence int64
}

func New(db *sql.DB) (*Store, error) {
	_, e := db.Exec(`CREATE TABLE IF NOT EXISTS billing_schema(id INTEGER PRIMARY KEY CHECK(id=1),version INTEGER NOT NULL); INSERT OR IGNORE INTO billing_schema VALUES(1,0);
 CREATE TABLE IF NOT EXISTS billing_key(id INTEGER PRIMARY KEY CHECK(id=1),secret BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS billing_accounts(tenant TEXT PRIMARY KEY,state TEXT NOT NULL DEFAULT 'trial',sequence INTEGER NOT NULL DEFAULT 0,grace INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS billing_events(id TEXT PRIMARY KEY,tenant TEXT NOT NULL,data BLOB NOT NULL,applied INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS billing_credits(id TEXT PRIMARY KEY,tenant TEXT NOT NULL,amount INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS billing_checkouts(tenant TEXT NOT NULL,key TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(tenant,key));`)
	if e != nil {
		return nil, e
	}
	// Namespace historical local-mock IDs once; different customers may choose
	// the same deterministic fixture event ID without interfering with each other.
	tx, e := db.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var version int
	if e = tx.QueryRow("SELECT version FROM billing_schema WHERE id=1").Scan(&version); e != nil {
		return nil, e
	}
	if version > 1 {
		return nil, ErrInvalid
	}
	if version == 0 {
		if _, e = tx.Exec("UPDATE billing_events SET id=tenant||'/'||id; UPDATE billing_credits SET id=tenant||'/'||id; UPDATE billing_schema SET version=1 WHERE id=1"); e != nil {
			return nil, e
		}
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	key := make([]byte, 32)
	if _, e = rand.Read(key); e != nil {
		return nil, e
	}
	if _, e = db.Exec("INSERT OR IGNORE INTO billing_key VALUES(1,?)", key); e != nil {
		return nil, e
	}
	if e = db.QueryRow("SELECT secret FROM billing_key WHERE id=1").Scan(&key); e != nil {
		return nil, e
	}
	return &Store{DB: db, key: key, Now: time.Now}, nil
}
func (s *Store) Sign(data []byte) string {
	timestamp := strconv.FormatInt(s.Now().Unix(), 10)
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(timestamp + "."))
	mac.Write(data)
	return timestamp + "." + hex.EncodeToString(mac.Sum(nil))
}
func (s *Store) Checkout(ctx context.Context, tenant, key string) (string, error) {
	if key == "" || len(key) > 128 {
		return "", ErrInvalid
	}
	sum := sha256.Sum256([]byte(tenant + "/" + key))
	id := "mock-" + hex.EncodeToString(sum[:16])
	_, e := s.DB.ExecContext(ctx, "INSERT OR IGNORE INTO billing_checkouts VALUES(?,?,?)", tenant, key, id)
	return id, e
}
func (s *Store) Apply(ctx context.Context, data []byte, signature string) error {
	stamp, digest, ok := strings.Cut(signature, ".")
	if !ok {
		return ErrInvalid
	}
	signed, e := strconv.ParseInt(stamp, 10, 64)
	if e != nil {
		return ErrInvalid
	}
	if delta := s.Now().Unix() - signed; delta > 300 || delta < -30 {
		return ErrInvalid
	}
	got, e := hex.DecodeString(digest)
	if e != nil {
		return ErrInvalid
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(stamp + "."))
	mac.Write(data)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrInvalid
	}
	var v Event
	if json.Unmarshal(data, &v) != nil || v.ID == "" || len(v.ID) > 128 || v.Tenant == "" || v.Sequence < 1 || v.Amount < 0 || v.Amount > 1000000 {
		return ErrInvalid
	}
	switch v.Kind {
	case "paid", "failed", "canceled", "credit", "refund":
	default:
		return ErrInvalid
	}
	if v.At <= 0 || v.At > s.Now().Unix()+30 {
		return ErrInvalid
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var old []byte
	e = tx.QueryRowContext(ctx, "SELECT data FROM billing_events WHERE id=?", v.Tenant+"/"+v.ID).Scan(&old)
	if e == nil {
		if string(data) != string(old) {
			return ErrInvalid
		}
		return nil
	}
	if e != sql.ErrNoRows {
		return e
	}
	if _, e = tx.ExecContext(ctx, "INSERT OR IGNORE INTO billing_accounts(tenant) VALUES(?)", v.Tenant); e != nil {
		return e
	}
	var seq int64
	if e = tx.QueryRowContext(ctx, "SELECT sequence FROM billing_accounts WHERE tenant=?", v.Tenant).Scan(&seq); e != nil {
		return e
	}
	adjustment := v.Kind == "credit" || v.Kind == "refund"
	applied := adjustment || v.Sequence > seq
	if applied {
		if v.Kind == "credit" || v.Kind == "refund" {
			if v.Amount < 1 {
				return ErrInvalid
			}
			if _, e = tx.ExecContext(ctx, "INSERT INTO billing_credits VALUES(?,?,?)", v.Tenant+"/"+v.ID, v.Tenant, v.Amount); e != nil {
				return e
			}
			// Adjustments deduplicate by event ID, independent of entitlement ordering.
		} else {
			state := "active"
			grace := int64(0)
			if v.Kind == "failed" {
				state = "grace"
				grace = v.At + 86400
			}
			if v.Kind == "canceled" {
				state = "canceled"
				grace = 1
			}
			if _, e = tx.ExecContext(ctx, "UPDATE billing_accounts SET state=?,sequence=?,grace=? WHERE tenant=?", state, v.Sequence, grace, v.Tenant); e != nil {
				return e
			}
			_, e = tx.ExecContext(ctx, "INSERT INTO usage_entitlements VALUES(?,?) ON CONFLICT(tenant) DO UPDATE SET until=excluded.until", v.Tenant, grace)
		}
		if e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO billing_events VALUES(?,?,?,?)", v.Tenant+"/"+v.ID, v.Tenant, data, applied); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) Invoice(ctx context.Context, tenant string) (Invoice, error) {
	r := Invoice{Simulated: true, Tariff: "poc-count-v1", Unit: "mock microcredits", State: "trial"}
	e := s.DB.QueryRowContext(ctx, "SELECT state,sequence,grace FROM billing_accounts WHERE tenant=?", tenant).Scan(&r.State, &r.LastSequence, &r.GraceUntil)
	if e != nil && e != sql.ErrNoRows {
		return r, e
	}
	if e = s.DB.QueryRowContext(ctx, "SELECT coalesce(sum(amount),0) FROM usage_charges WHERE tenant=?", tenant).Scan(&r.Charges); e != nil {
		return r, e
	}
	if e = s.DB.QueryRowContext(ctx, "SELECT coalesce(sum(amount),0) FROM billing_credits WHERE tenant=?", tenant).Scan(&r.Credits); e != nil {
		return r, e
	}
	r.Due = r.Charges - r.Credits
	if r.Due < 0 {
		r.Due = 0
	}
	return r, nil
}
