package control

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"rooklet.local/rooklet/abi"
	"time"
)

// Routes has its own durable database: consumer effects do not participate in the
// publisher transaction. Authenticated transport is responsible for event origin.
const RouteTTL = 5 * time.Minute

type Routes struct{ db *sql.DB }

func OpenRoutes(path string) (*Routes, error) {
	s, err := Open(path)
	if err != nil {
		return nil, err
	}
	_, err = s.db.Exec("CREATE TABLE IF NOT EXISTS routes(tenant TEXT,project TEXT,endpoint TEXT,generation INTEGER NOT NULL,release TEXT NOT NULL,valid_until INTEGER NOT NULL,PRIMARY KEY(tenant,project,endpoint))")
	if err != nil {
		s.Close()
		return nil, err
	}
	return &Routes{s.db}, nil
}
func (r *Routes) Close() error { return r.db.Close() }
func (r *Routes) Apply(ctx context.Context, e Event) error {
	if !validScope(e.Scope) || !validID(e.Endpoint) || !validID(e.Release) || e.Generation < 1 {
		return ErrInvalid
	}
	if e.ValidUntil <= time.Now().UnixMilli() {
		return nil
	}
	if e.ValidUntil > time.Now().Add(RouteTTL+time.Second).UnixMilli() {
		return ErrInvalid
	}
	_, err := r.db.ExecContext(ctx, "INSERT INTO routes VALUES(?,?,?,?,?,?) ON CONFLICT(tenant,project,endpoint) DO UPDATE SET generation=excluded.generation,release=excluded.release,valid_until=excluded.valid_until WHERE excluded.generation>routes.generation OR (excluded.generation=routes.generation AND excluded.release=routes.release AND excluded.valid_until>routes.valid_until)", e.Scope.Tenant, e.Scope.Project, e.Endpoint, e.Generation, e.Release, e.ValidUntil)
	return err
}
func (r *Routes) Get(ctx context.Context, sc Scope, endpoint string) (Event, error) {
	e := Event{Scope: sc, Endpoint: endpoint}
	err := r.db.QueryRowContext(ctx, "SELECT generation,release,valid_until FROM routes WHERE tenant=? AND project=? AND endpoint=? AND valid_until>?", sc.Tenant, sc.Project, endpoint, time.Now().UnixMilli()).Scan(&e.Generation, &e.Release, &e.ValidUntil)
	return e, notFound(err)
}

// Refresh reconstructs routes from authoritative metadata when events were lost.
// Each scan is keyset-paginated and scope-bound; generations fence overlap.
func (s *Store) Refresh(ctx context.Context, r EventSink, sc Scope, after string, limit int) (string, error) {
	endpoints, err := s.ListEndpoints(ctx, sc, after, limit)
	if err != nil {
		return "", err
	}
	for _, e := range endpoints {
		after = e.ID
		if e.Generation > 0 {
			if err = r.Apply(ctx, Event{Scope: sc, Endpoint: e.ID, Release: e.Active, Generation: e.Generation, ValidUntil: time.Now().Add(RouteTTL).UnixMilli()}); err != nil {
				return "", err
			}
		}
	}
	return after, nil
}

type correlationKey struct{}

type PreviewRunner interface {
	Run(context.Context, string, []byte) ([]byte, error)
}

// Preview executes a pinned immutable release through the isolated runner. It
// creates no deployment or route event; production generations are untouched.
func (s *Service) Preview(ctx context.Context, sc Scope, id string, request abi.Request) (abi.Response, error) {
	var response abi.Response
	if !s.admit() {
		return response, ErrBusy
	}
	defer s.release()
	runner, ok := s.Validator.(PreviewRunner)
	if !ok && s.Executor == nil {
		return response, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	invocationID, _ := ctx.Value(correlationKey{}).(string)
	if invocationID == "" {
		invocationID = rand.Text()
	}
	deadline, _ := ctx.Deadline()
	request.Metadata = abi.Metadata{InvocationID: invocationID, DeadlineUnixMilli: deadline.UnixMilli()}
	if _, err := abi.EncodeRequest(request); err != nil {
		return response, ErrInvalid
	}
	pin := fmt.Sprintf("%x", rand.Text())
	r, err := s.Store.Pin(ctx, sc, id, pin, time.Minute)
	if err != nil {
		return response, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Store.Unpin(cleanup, sc, pin)
	}()
	if s.Executor != nil {
		return s.execute(context.WithValue(ctx, previewUsageKey{}, true), sc, r, request)
	}
	data, err := s.ReadArtifact(ctx, sc, r.Artifact)
	if err != nil {
		return response, err
	}
	payload, err := json.Marshal(struct {
		Wasm    []byte
		Request abi.Request
	}{data, request})
	if err != nil {
		return response, err
	}
	result, err := runner.Run(ctx, "preview", payload)
	if err != nil {
		return response, err
	}
	if err = json.Unmarshal(result, &response); err != nil {
		return abi.Response{}, ErrInvalidArtifact
	}
	frame, err := abi.EncodeResponse(response)
	if err != nil {
		return abi.Response{}, ErrInvalidArtifact
	}
	response, err = abi.DecodeResponse(frame)
	if err != nil {
		return abi.Response{}, ErrInvalidArtifact
	}
	if err = ctx.Err(); err != nil {
		return abi.Response{}, err
	}
	return response, nil
}
