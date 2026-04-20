// Package clusterapp wires the actual gateway/worker commands to remote execution.
package clusterapp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/gateway"
	"rooklet.local/rooklet/internal/placement"
	"rooklet.local/rooklet/internal/remote"
	"rooklet.local/rooklet/internal/usage"
	"strings"
	"sync"
	"syscall"
	"time"
)

type WorkerAddress struct {
	ID, Address, ServerName string
	Region                  string `json:",omitempty"`
}
type Config struct {
	ExecutorRoot                                    string `json:",omitempty"`
	Regional                                        bool   `json:",omitempty"` // workers may start before release activation to accept authenticated probes
	Listen, Cert, Key, CA, ControlName, SnapshotURL string
	Tenant, Project, Endpoint                       string
	WorkerID, EpochFile, GatewayName                string
	Executor, Cgroup                                string
	Registry, Journal                               string
	Workers                                         []WorkerAddress
	PlacementPolicy                                 placement.Policy
	Region                                          string
}

// Run reads a private, bounded config. Credentials enter via the environment and
// are never part of CLI arguments, logs, snapshots on disk, or journal rows.
func Run(role, path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	var c Config
	d := json.NewDecoder(io.LimitReader(f, 64<<10))
	d.DisallowUnknownFields()
	if e = d.Decode(&c); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return remote.ErrProtocol
	}
	if c.Tenant == "" || c.Project == "" || c.Endpoint == "" || c.SnapshotURL == "" || c.Listen == "" {
		return remote.ErrProtocol
	}
	credential := os.Getenv("ROOKLET_INVOCATION_TOKEN")
	if len(credential) < 32 {
		return errors.New("scoped invocation credential required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	clientTLS, e := remote.TLSConfig(c.Cert, c.Key, c.CA, c.ControlName, false)
	if e != nil {
		return e
	}
	httpClient := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS, MaxConnsPerHost: 2, MaxIdleConns: 2}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer httpClient.CloseIdleConnections()
	source := remote.HTTPSource{Client: httpClient, URL: c.SnapshotURL, Token: credential}
	cache, e := remote.NewCache(1, 32<<20)
	if e != nil {
		return e
	}
	initial, cancel := context.WithTimeout(ctx, 3*time.Second)
	e = remote.Refresh(initial, source, cache)
	cancel()
	if e != nil && !(role == "worker" && c.Regional) {
		return fmt.Errorf("initial runtime snapshot: %w", e)
	}
	if _, e = cache.Get(c.Tenant, c.Project, c.Endpoint, time.Now()); e != nil && !(role == "worker" && c.Regional) {
		return e
	}
	var background sync.WaitGroup
	events := make(chan struct{}, 1)
	background.Add(2)
	go func() {
		defer background.Done()
		source.WatchEvents(ctx, strings.Replace(c.SnapshotURL, "/worker/snapshot/", "/worker/events/", 1), events)
	}()
	go func() { defer background.Done(); remote.Reconcile(ctx, source, cache, events, 5*time.Second) }()
	defer func() { stop(); background.Wait() }()
	if role == "worker" {
		return serveWorker(ctx, c, cache)
	}
	if role == "gateway" {
		return serveGateway(ctx, c, cache, usage.Client{HTTP: httpClient, URL: strings.Replace(c.SnapshotURL, "/worker/snapshot/", "/worker/usage/", 1), Token: credential})
	}
	return remote.ErrProtocol
}
func serveWorker(ctx context.Context, c Config, cache *remote.Cache) error {
	epoch, release, e := remote.HoldEpoch(c.EpochFile)
	if e != nil {
		return e
	}
	defer release()
	supervisor, e := executor.New(executor.Config{RootBase: c.ExecutorRoot, Binary: c.Executor, CgroupRoot: c.Cgroup, MemoryBytes: 256 << 20, MaxSlots: 2, PerTenant: 1, Timeout: executor.InvocationLimit, PreparationTimeout: executor.PreparationLimit, WarmTimeout: executor.WarmLimit, MaxCompilers: 1})
	if e != nil {
		return e
	}
	defer supervisor.Close()
	diagnostics, e := NewDiagnostics(os.Stderr, 64)
	if e != nil {
		return e
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = diagnostics.Close(cleanup)
	}()
	runner := workerRunner{runner: remote.SerialRunner(supervisor), diagnostics: diagnostics, worker: c.WorkerID}
	// Deployment preparation compiles verified snapshot bytes without guest execution.
	// One synchronous startup call and one periodic goroutine bound all warm work.
	prepare := func() error {
		s, err := cache.Get(c.Tenant, c.Project, c.Endpoint, time.Now())
		if err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, executor.PreparationLimit)
		defer cancel()
		out, _, err := runner.Invoke(call, s.Tenant, executor.Request{Wasm: s.Wasm, ArtifactDigest: s.Digest, Prefetch: true})
		if err != nil {
			return err
		}
		if out.Error != "" {
			return errors.New(out.Error)
		}
		return nil
	}
	if e = prepare(); e != nil && !c.Regional {
		return fmt.Errorf("deployment prefetch: %w", e)
	}
	prepared, stopPreparation := context.WithCancel(ctx)
	preparationDone := make(chan struct{})
	go func() {
		defer close(preparationDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-prepared.Done():
				return
			case <-ticker.C:
				_ = prepare()
			}
		}
	}()
	defer func() { stopPreparation(); <-preparationDone }()
	worker, e := remote.NewWorker(c.WorkerID, epoch, cache, runner, 2)
	if e != nil {
		return e
	}
	if c.Regional {
		worker.ProbeScope = &remote.Binding{Tenant: c.Tenant, Project: c.Project, Endpoint: c.Endpoint}
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), remote.ExecutionServerTimeout)
		defer cancel()
		worker.Close(cleanup)
	}()
	config, e := remote.TLSConfig(c.Cert, c.Key, c.CA, "", true)
	if e != nil {
		return e
	}
	listener, e := net.Listen("tcp", c.Listen)
	if e != nil {
		return e
	}
	defer listener.Close()
	fmt.Fprintf(os.Stderr, "worker ready id=%s epoch=%d\n", c.WorkerID, epoch)
	return (remote.Server{TLS: config, Peer: c.GatewayName, MaxConnections: 8, Timeout: remote.ExecutionServerTimeout, Handle: worker.Handle}).Serve(ctx, listener)
}
func serveGateway(ctx context.Context, c Config, cache *remote.Cache, accounting usage.Client) error {
	_, unlock, e := remote.HoldEpoch(c.Journal + ".owner")
	if e != nil {
		return e
	}
	defer unlock()
	ids := make([]string, 0, len(c.Workers))
	clients := map[string]remote.Client{}
	for _, w := range c.Workers {
		config, e := remote.TLSConfig(c.Cert, c.Key, c.CA, w.ServerName, false)
		if e != nil {
			return e
		}
		ids = append(ids, w.ID)
		clients[w.ID] = remote.Client{Address: w.Address, TLS: config, Timeout: remote.ExecutionClientTimeout}
	}
	registry, e := remote.NewRegistry(c.Registry, ids, remote.HeartbeatFreshness)
	if e != nil {
		return e
	}
	defer registry.Close()
	journal, e := remote.OpenJournal(c.Journal, 10000)
	if e != nil {
		return e
	}
	defer journal.Close()
	if c.Region == "" {
		c.Region = "local"
	}
	if c.PlacementPolicy == "" {
		c.PlacementPolicy = placement.RoundRobin
	}
	candidates := make([]placement.Candidate, 0, len(ids))
	for i, id := range ids {
		region := c.Region
		if c.Workers[i].Region != "" {
			region = c.Workers[i].Region
		}
		candidates = append(candidates, placement.Candidate{ID: id, Region: region, Runtime: "function-abi-v1", Tenant: c.Tenant, Slots: 1, MemoryAvailable: 256 << 20, MemoryPerSlot: 256 << 20})
	}
	if e = registry.ConfigurePlacement(c.PlacementPolicy, candidates); e != nil {
		return e
	}
	dispatcher := &remote.Dispatcher{Accounting: accounting, Registry: registry, Journal: journal, Cache: cache, Clients: clients, Placement: placement.Request{Tenant: c.Tenant, Region: c.Region, Runtime: "function-abi-v1", MemoryBytes: 256 << 20}}
	var metering sync.WaitGroup
	meterCtx, stopMeter := context.WithCancel(ctx)
	metering.Add(1)
	go func() {
		defer metering.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-meterCtx.Done():
				return
			case <-ticker.C:
				call, cancel := context.WithTimeout(meterCtx, 2*time.Second)
				_ = accounting.Flush(call, journal.Usage)
				cancel()
			}
		}
	}()
	defer func() { stopMeter(); metering.Wait() }()
	poll := func() {
		for _, id := range ids {
			call, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			_ = dispatcher.Poll(call, id)
			cancel()
		}
	}
	poll()
	polling, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-polling.Done():
				return
			case <-ticker.C:
				poll()
			}
		}
	}()
	defer func() { stop(); <-done }()
	diagnostics, e := NewDiagnostics(os.Stdout, 64)
	if e != nil {
		return e
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_ = diagnostics.Close(cleanup)
	}()
	handler := invocationHandler(c, cache, dispatcher, journal, diagnostics, time.Now)
	listener, e := net.Listen("tcp", c.Listen)
	if e != nil {
		return e
	}
	defer listener.Close()
	limited, e := gateway.LimitListener(listener, 32)
	if e != nil {
		return e
	}
	server := newGatewayHTTPServer(ctx, handler)
	shutdown := make(chan struct{})
	go func() {
		defer close(shutdown)
		<-ctx.Done()
		cleanup, cancel := context.WithTimeout(context.Background(), remote.ExecutionServerTimeout)
		defer cancel()
		server.Shutdown(cleanup)
		server.Close()
	}()
	fmt.Fprintln(os.Stderr, "remote gateway ready")
	e = server.ServeTLS(limited, c.Cert, c.Key)
	if errors.Is(e, http.ErrServerClosed) {
		<-shutdown
		return nil
	}
	return e
}

// invocationDispatcher is the network boundary used by the HTTP admission path.
type invocationDispatcher interface {
	Invoke(context.Context, remote.Snapshot, abi.Request) (abi.Response, remote.Attempt, error)
}

func invocationHandler(c Config, cache *remote.Cache, dispatcher invocationDispatcher, journal *remote.Journal, diagnostics *Diagnostics, now func() time.Time) http.Handler {
	slots := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		health := r.Method == "GET" && r.URL.Path == "/health"
		if !health && (r.Method != "POST" || r.URL.Path != "/invoke") {
			http.Error(w, "route_not_found", 404)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "capacity_unavailable", 503)
			return
		}
		snapshot, e := cache.Get(c.Tenant, c.Project, c.Endpoint, time.Now())
		token := r.Header.Get("Authorization")
		if len(token) < 7 || token[:7] != "Bearer " {
			http.Error(w, "access_denied", 403)
			return
		}
		hash := remote.CredentialHash(token[7:])
		if e != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(snapshot.CredentialHash)) != 1 {
			http.Error(w, "access_denied", 403)
			return
		}

		if health {
			var workers []remote.WorkerHealth
			if source, ok := dispatcher.(interface {
				Health(time.Time) []remote.WorkerHealth
			}); ok {
				workers = source.Health(now())
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(struct {
				RouteGeneration    uint64
				SecurityValidUntil int64
				Workers            []remote.WorkerHealth
			}{snapshot.Generation, snapshot.SecurityUntil, workers})
			return
		}
		quota, cancelQuota := context.WithTimeout(r.Context(), time.Second)
		rateErr := journal.AdmitTenant(quota, c.Tenant, now())
		cancelQuota()
		if rateErr != nil {
			if errors.Is(rateErr, remote.ErrRateLimit) {
				http.Error(w, "tenant_quota_exceeded", 429)
			} else {
				http.Error(w, "capacity_unavailable", 503)
			}
			return
		}
		var request abi.Request
		decode := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
		decode.DisallowUnknownFields()
		if decode.Decode(&request) != nil || decode.Decode(new(any)) != io.EOF {
			http.Error(w, "request_invalid", 400)
			return
		}
		request.Metadata = abi.Metadata{}
		call, cancel := context.WithTimeout(r.Context(), executor.InvocationLimit)
		defer cancel()
		var entropy [8]byte
		if _, e := rand.Read(entropy[:]); e != nil {
			http.Error(w, "capacity_unavailable", 503)
			return
		}
		snapshot = snapshot.Select(binary.LittleEndian.Uint64(entropy[:]))
		response, attempt, e := dispatcher.Invoke(call, snapshot, request)
		w.Header().Set("X-Release-ID", snapshot.Release)
		w.Header().Set("X-Invocation-ID", attempt.InvocationID)
		w.Header().Set("X-Attempt-ID", attempt.AttemptID)
		w.Header().Set("X-Worker-ID", attempt.Lease.PID.Worker)
		// Offer is nonblocking even if the single diagnostic writer is stalled.
		diagnostics.Offer(Diagnostic{Invocation: attempt.InvocationID, Attempt: attempt.AttemptID, Worker: attempt.Lease.PID.Worker, State: attempt.State, Started: attempt.DidStart})
		if e != nil {
			code := "capacity_unavailable"
			if errors.Is(e, remote.ErrUnknown) {
				code = "execution_outcome_unknown"
			}
			http.Error(w, code, 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if json.NewEncoder(w).Encode(response) == nil {
			cleanup, finish := context.WithTimeout(context.Background(), time.Second)
			_ = journal.Delivered(cleanup, attempt.AttemptID)
			finish()
		}
	})
}

// Root cancellation reaches admitted dispatches before graceful shutdown waits.
func newGatewayHTTPServer(ctx context.Context, handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx }, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}, ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: remote.ExecutionServerTimeout, IdleTimeout: time.Second, MaxHeaderBytes: 8192}
}
