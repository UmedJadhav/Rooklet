package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"rooklet.local/rooklet/internal/executor"
)

const RegionalProfile = "regional-v1-wazero-1.12.0"

const RouteTTL = 5 * time.Minute
const SecurityTTL = 30 * time.Second
const ClockSkew = 100 * time.Millisecond

// Snapshot is a scoped capability obtained from authenticated control state.
// Environment includes secrets: never log it or persist it in the journal.
type Snapshot struct {
	Home, Failover                                             string `json:",omitempty"`
	Tenant, Project, Endpoint, Release, Digest, CredentialHash string
	Generation                                                 uint64
	RouteUntil, SecurityUntil                                  int64
	Wasm                                                       []byte
	Environment                                                map[string]string
	// Candidate is a second immutable release in the same fenced route.
	// Nested candidates are forbidden and both artifacts share a byte ceiling.
	Candidate *Snapshot `json:",omitempty"`
	Percent   int       `json:",omitempty"`
}

func CredentialHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func (s Snapshot) key() string { return s.Tenant + "/" + s.Project + "/" + s.Endpoint }
func (s Snapshot) valid(now time.Time) bool {
	if s.Home == "" && s.Failover != "" || s.Home != "" && (!validID(s.Home) || s.Failover != "" && (!validID(s.Failover) || s.Failover == s.Home)) {
		return false
	}
	if s.Percent < 0 || s.Percent > 100 || (s.Candidate == nil && s.Percent != 0) {
		return false
	}
	if s.Candidate != nil {
		c := s.Candidate
		if c.Home != s.Home || c.Failover != s.Failover || c.Candidate != nil || c.Percent != 0 || !c.valid(now) || c.key() != s.key() || c.Generation != s.Generation || c.CredentialHash != s.CredentialHash || c.SecurityUntil != s.SecurityUntil || c.RouteUntil != s.RouteUntil || c.Release == s.Release {
			return false
		}
	}
	if !validID(s.Tenant) || !validID(s.Project) || !validID(s.Endpoint) || !validID(s.Release) || s.Generation == 0 || !executor.ValidArtifactDigest(s.Digest) || !executor.ValidArtifactDigest(s.CredentialHash) || len(s.Wasm) == 0 || len(s.Wasm) > executor.MaxArtifact || len(s.Environment) > 32 {
		return false
	}
	sum := sha256.Sum256(s.Wasm)
	if hex.EncodeToString(sum[:]) != s.Digest {
		return false
	}
	size := 0
	for k, v := range s.Environment {
		size += len(k) + len(v)
	}
	if size > 4096 {
		return false
	}
	return s.RouteUntil > now.Add(ClockSkew).UnixNano() && s.RouteUntil <= now.Add(RouteTTL).UnixNano() && s.SecurityUntil > now.Add(ClockSkew).UnixNano() && s.SecurityUntil <= now.Add(SecurityTTL).UnixNano()
}
func cloneSnapshot(s Snapshot) Snapshot {
	if s.Candidate != nil {
		c := cloneSnapshot(*s.Candidate)
		s.Candidate = &c
	}
	s.Wasm = append([]byte(nil), s.Wasm...)
	env := make(map[string]string, len(s.Environment))
	for k, v := range s.Environment {
		env[k] = v
	}
	s.Environment = env
	return s
}

type Cache struct {
	mu                          sync.Mutex
	entries                     map[string]Snapshot
	maxEntries, maxBytes, bytes int
}

func NewCache(entries, bytes int) (*Cache, error) {
	if entries < 1 || entries > 64 || bytes < executor.MaxArtifact || bytes > 256<<20 {
		return nil, ErrProtocol
	}
	return &Cache{entries: map[string]Snapshot{}, maxEntries: entries, maxBytes: bytes}, nil
}

// Apply is shared by periodic reconciliation and event-triggered refresh. Losing
// events never disables reconciliation. Keys retain generation high-water marks;
// bounded cardinality rejects new keys instead of forgetting a fencing history.
func (c *Cache) Apply(s Snapshot, now time.Time) error {
	if !s.valid(now) {
		return ErrProtocol
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	old, ok := c.entries[s.key()]
	if ok && (s.Generation < old.Generation || s.Generation == old.Generation && (!sameRoute(s, old) || s.RouteUntil < old.RouteUntil || s.SecurityUntil < old.SecurityUntil)) {
		return ErrStale
	}
	if !ok && len(c.entries) >= c.maxEntries || c.bytes-snapshotBytes(old)+snapshotBytes(s) > c.maxBytes {
		return ErrUnavailable
	}
	c.bytes += snapshotBytes(s) - snapshotBytes(old)
	c.entries[s.key()] = cloneSnapshot(s)
	return nil
}
func (c *Cache) Get(tenant, project, endpoint string, now time.Time) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.entries[tenant+"/"+project+"/"+endpoint]
	if !ok || now.Add(ClockSkew).UnixNano() >= s.RouteUntil || now.Add(ClockSkew).UnixNano() >= s.SecurityUntil {
		return Snapshot{}, ErrStale
	}
	return cloneSnapshot(s), nil
}

// Expire drops sensitive bytes and immutable artifact bytes when grants expire;
// route identity/generation remains a bounded tombstone to fence old events.
func (c *Cache) Expire(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, s := range c.entries {
		if now.Add(ClockSkew).UnixNano() >= s.SecurityUntil || now.Add(ClockSkew).UnixNano() >= s.RouteUntil {
			c.bytes -= snapshotBytes(s)
			s.Wasm = nil
			s.Environment = nil
			if s.Candidate != nil {
				s.Candidate.Wasm = nil
				s.Candidate.Environment = nil
			}
			c.entries[k] = s
		}
	}
}

type Source interface {
	Fetch(context.Context) (Snapshot, error)
}
type HTTPSource struct {
	Client     *http.Client
	URL, Token string
}

func (s HTTPSource) Fetch(ctx context.Context) (Snapshot, error) {
	var out Snapshot
	u, e := url.Parse(s.URL)
	if e != nil || u.Scheme != "https" || s.Client == nil {
		return out, ErrProtocol
	}
	r, e := http.NewRequestWithContext(ctx, "GET", s.URL, nil)
	if e != nil {
		return out, e
	}
	r.Header.Set("Authorization", "Bearer "+s.Token)
	r.Header.Set("X-Rooklet-Runtime", RegionalProfile)
	response, e := s.Client.Do(r)
	if e != nil {
		return out, e
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return out, ErrUnavailable
	}
	b, e := io.ReadAll(io.LimitReader(response.Body, (30<<20)+1))
	if e != nil || len(b) > 30<<20 {
		return out, ErrProtocol
	}
	if e = json.Unmarshal(b, &out); e != nil {
		return out, ErrProtocol
	}
	if out.CredentialHash != CredentialHash(s.Token) {
		return Snapshot{}, ErrProtocol
	}
	return out, nil
}

// Refresh retries only the safe read, at most three times, with the same caller
// deadline. Execution has no retry API. Events are coalesced by the caller's
// capacity-one notification channel and never carry authoritative state.
func Refresh(ctx context.Context, source Source, cache *Cache) error {
	var last error
	for i := 0; i < 3; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s, e := source.Fetch(ctx)
		if e == nil {
			return cache.Apply(s, time.Now())
		}
		last = e
		if i < 2 {
			timer := time.NewTimer(time.Duration(i+1) * 20 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return last
}
func Reconcile(ctx context.Context, source Source, cache *Cache, events <-chan struct{}, interval time.Duration) {
	if interval <= 0 || interval > SecurityTTL/2 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-events:
			if !ok {
				events = nil
			}
		case <-ticker.C:
		}
		cache.Expire(time.Now())
		refresh, cancel := context.WithTimeout(ctx, time.Second)
		_ = Refresh(refresh, source, cache)
		cancel()
	}
}

// WatchEvents polls one bounded coalesced outbox hint per second. It never
// applies event content as authority. Reordered hints cannot regress the cursor.
func (s HTTPSource) WatchEvents(ctx context.Context, eventURL string, events chan<- struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var generation uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		call, cancel := context.WithTimeout(ctx, time.Second)
		r, e := http.NewRequestWithContext(call, "GET", eventURL, nil)
		if e != nil {
			cancel()
			return
		}
		r.Header.Set("Authorization", "Bearer "+s.Token)
		response, e := s.Client.Do(r)
		if e == nil {
			var hint struct{ Generation uint64 }
			if response.StatusCode == 200 {
				b, err := io.ReadAll(io.LimitReader(response.Body, 1025))
				if err == nil && len(b) <= 1024 && json.Unmarshal(b, &hint) == nil && hint.Generation > generation {
					generation = hint.Generation
					select {
					case events <- struct{}{}:
					default:
					}
				}
			}
			response.Body.Close()
		}
		cancel()
	}
}

// Select uses server-generated entropy, never a customer-controlled routing header.
// It returns a standalone copy that pins the release for the entire attempt.
func (s Snapshot) Select(bucket uint64) Snapshot {
	if s.Candidate != nil && bucket%100 < uint64(s.Percent) {
		return cloneSnapshot(*s.Candidate)
	}
	s.Candidate = nil
	s.Percent = 0
	return s
}
func snapshotBytes(s Snapshot) int {
	n := len(s.Wasm)
	if s.Candidate != nil {
		n += len(s.Candidate.Wasm)
	}
	return n
}
func sameRoute(a, b Snapshot) bool {
	if a.Home != b.Home || a.Failover != b.Failover || a.Release != b.Release || a.Digest != b.Digest || a.Percent != b.Percent || (a.Candidate == nil) != (b.Candidate == nil) {
		return false
	}
	return a.Candidate == nil || a.Candidate.Binding() == b.Candidate.Binding()
}

// Resolve authorizes either release of the current route. Older generations
// cannot start, but a worker that has started owns its immutable bytes locally.
func (c *Cache) Resolve(b Binding, now time.Time) (Snapshot, error) {
	s, err := c.Get(b.Tenant, b.Project, b.Endpoint, now)
	if err != nil {
		return Snapshot{}, err
	}
	if s.Binding() == b {
		s.Candidate = nil
		s.Percent = 0
		return s, nil
	}
	if s.Candidate != nil && s.Candidate.Binding() == b {
		return *s.Candidate, nil
	}
	return Snapshot{}, ErrStale
}
