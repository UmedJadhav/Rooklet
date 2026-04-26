package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"golang.org/x/sys/unix"
	"net"
	"net/http"
	"os"
	"os/signal"
	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/gateway"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/validator"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	logRetention := flag.Duration("log-retention", 24*time.Hour, "tenant log retention, greater than zero and at most 24h")
	regions := flag.String("regions", "", "private two-region backend configuration; control authority only")
	db := flag.String("db", "", "metadata database")
	routes := flag.String("routes", "", "consumer route database")
	addr := flag.String("listen", "127.0.0.1:8090", "development management address")
	objectURL := flag.String("objects", "http://127.0.0.1:8091", "private blob endpoint")
	binary := flag.String("validator", "", "trusted validator executable")
	cgroup := flag.String("cgroup", "", "dedicated delegated Linux cgroup root")
	tenant := flag.String("tenant", "dev", "development token tenant")
	project := flag.String("project", "dev", "development token project")
	localMock := flag.Bool("local-mock", false, "LOCAL DEMO ONLY: explicit mock identity and key service, loopback TLS required")
	development := flag.Bool("development", false, "explicit Phase 5 local lab transport (not tenant isolation)")
	identityDB := flag.String("identity-db", "", "durable identity database")
	issuer := flag.String("issuer", "", "immutable OIDC issuer")
	introspection := flag.String("introspection", "", "HTTPS provider introspection endpoint")
	certificate := flag.String("tls-cert", "", "external TLS certificate")
	privateKey := flag.String("tls-key", "", "external TLS private key")
	executorBinary := flag.String("executor", "", "trusted tenant helper")
	executorGroup := flag.String("executor-cgroup", "", "dedicated executor cgroup root")
	executorRoot := flag.String("executor-root", "", "owned private directory on an executable filesystem")
	workerCA := flag.String("worker-ca", "", "CA for authenticated scoped artifact readers")
	kmsKey := flag.String("kms-key", "", "existing immutable AWS KMS key ARN; no provisioning")
	kmsRegion := flag.String("kms-region", "", "approved AWS KMS region")
	kmsProfile := flag.String("kms-profile", "", "existing approved SDK credential profile")
	flag.Parse()
	provider, keys, providerErr := selectProviders(providerMode{TLSCert: *certificate, TLSKey: *privateKey, WorkerCA: *workerCA, IdentityDB: *identityDB, Executor: *executorBinary, ExecutorGroup: *executorGroup, LocalMock: *localMock, Development: *development, Address: *addr, Objects: *objectURL, Issuer: *issuer, Introspection: *introspection, KMSKey: *kmsKey, KMSRegion: *kmsRegion, KMSProfile: *kmsProfile, MockIdentities: os.Getenv("ROOKLET_MOCK_IDENTITIES"), MockKey: os.Getenv("ROOKLET_MOCK_KEY")})
	if providerErr != nil {
		return providerErr
	}
	if !*development && (*executorBinary == "" || *executorGroup == "" || *workerCA == "" || *identityDB == "" || *certificate == "" || *privateKey == "" || (!*localMock && (*issuer == "" || *introspection == ""))) {
		return fmt.Errorf("identity database, issuer, introspection and TLS certificate/key required")
	}
	if *development {
		host, _, e := net.SplitHostPort(*addr)
		if e != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("development listener must be loopback")
		}
	}
	if *db == "" || *routes == "" {
		return fmt.Errorf("db and routes required")
	}
	lock, err := os.OpenFile(*db+".control.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("control authority already active")
	}
	store, err := control.Open(*db)
	if err != nil {
		return err
	}
	defer store.Close()
	if *logRetention <= 0 || *logRetention > 24*time.Hour {
		return fmt.Errorf("log-retention must be within (0,24h]")
	}
	store.LogRetention = *logRetention
	routeStore, err := control.OpenRoutes(*routes)
	if err != nil {
		return err
	}
	defer routeStore.Close()
	objects, err := blob.NewClient(*objectURL, os.Getenv("ROOKLET_BLOB_TOKEN"))
	if err != nil {
		return err
	}
	v, err := validator.New(*binary, *cgroup, 512<<20, 20*time.Second)
	if err != nil {
		return err
	}
	if err = v.Recover(context.Background()); err != nil {
		return err
	}
	service := control.NewService(store, objects, v)
	if *localMock {
		service.ObserveExecutionFailure = func(event control.ExecutionFailure) {
			_ = json.NewEncoder(os.Stderr).Encode(struct {
				Kind string
				control.ExecutionFailure
			}{"execution_failure", event})
		}
	}
	if err = configureRegions(service, *regions); err != nil {
		return err
	}
	service.ExecutorMemoryLimit = 256 << 20
	if !*development {
		supervisor, e := executor.New(executor.Config{RootBase: *executorRoot, Binary: *executorBinary, CgroupRoot: *executorGroup, MemoryBytes: 256 << 20, MaxSlots: 4, PerTenant: 1, Timeout: executor.InvocationLimit, PreparationTimeout: executor.PreparationLimit, WarmTimeout: executor.WarmLimit, MaxCompilers: 2})
		if e != nil {
			return e
		}
		defer supervisor.Close()
		service.Executor = supervisor
		if keys != nil {
			if e = store.BindKey(context.Background(), keys.Reference()); e != nil {
				return e
			}
			service.Keys = keys
		}
	}
	var authority *identity.Store
	sc := control.Scope{Tenant: *tenant, Project: *project}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err = bootstrapDevelopment(ctx, store, sc, *development); err != nil {
		return err
	}

	var handler *control.HTTP
	if *development {
		handler, err = control.NewHTTP(service, sc, os.Getenv("ROOKLET_CONTROL_TOKEN"))
	} else {
		var e error
		authority, e = identity.Open(*identityDB)
		if e != nil {
			return e
		}
		defer authority.Close()
		handler, err = control.NewSecureHTTP(service, authority, provider)
	}
	if err != nil {
		return err
	}
	handler.OperatorToken = os.Getenv("ROOKLET_OPERATOR_TOKEN")
	server := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	if *localMock {
		fmt.Fprintln(os.Stderr, "LOCAL MOCK MODE: configured demonstration identities and local encryption key; NOT FOR PRODUCTION")
		server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Rooklet-Mode", "local-mock")
			handler.ServeHTTP(w, r)
		})
	}
	if !*development {
		caBytes, e := os.ReadFile(*workerCA)
		if e != nil {
			return e
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caBytes) {
			return fmt.Errorf("invalid worker CA")
		}
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	limited, err := gateway.LimitListener(listener, 32)
	if err != nil {
		listener.Close()
		return err
	}
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		if len(service.Regions) == 0 {
			return
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			// Separate from security/outbox maintenance: slow regional I/O cannot spend
			// its deadline. At most ten canaries, one sequential bounded observer.
			observation, cancel := context.WithTimeout(ctx, 3*time.Minute)
			if e := service.CheckRegionalRollouts(observation); e != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "regional observation delayed")
			}
			cancel()
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var after string
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Events accelerate convergence; every tick also performs an authoritative,
				// bounded keyset refresh. The cursor rolls over to renew existing route leases.
				maintenance, cancel := context.WithTimeout(ctx, 10*time.Second)
				if authority != nil {
					if e := service.SecurityMaintenance(maintenance, authority); e != nil && ctx.Err() == nil {
						fmt.Fprintln(os.Stderr, "security maintenance delayed")
					}
				}
				if e := service.Reconcile(maintenance, 100); e != nil && ctx.Err() == nil {
					fmt.Fprintln(os.Stderr, "reconciliation delayed")
				}
				if e := store.Deliver(maintenance, routeStore, 100); e != nil && ctx.Err() == nil {
					fmt.Fprintln(os.Stderr, "outbox delayed")
				}
				if *development {
					next, e := store.Refresh(maintenance, routeStore, sc, after, 100)
					if e == nil {
						if next == after {
							after = ""
						} else {
							after = next
						}
					}
				}

				if e := service.Collect(maintenance, 100); e != nil && ctx.Err() == nil {
					fmt.Fprintln(os.Stderr, "collection delayed")
				}
				cancel()
			}
		}
	}()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), executor.InvocationLimit+executor.CleanupLimit+time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
		_ = server.Close()
	}()
	if *development {
		err = server.Serve(limited)
	} else {

		err = server.ServeTLS(limited, *certificate, *privateKey)
	}
	stop()
	<-done
	<-monitorDone
	<-shutdownDone
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if closeErr := v.Close(closeCtx); closeErr != nil {
		return closeErr
	}
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func bootstrapDevelopment(ctx context.Context, store *control.Store, scope control.Scope, development bool) error {
	if !development {
		return nil
	}
	if e := store.BootstrapTenant(ctx, scope.Tenant); e != nil {
		return e
	}
	return store.CreateProject(ctx, scope, "bootstrap")
}
