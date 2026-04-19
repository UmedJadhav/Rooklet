package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/placement"
)

func certificates(t *testing.T, dir string) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, e := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	os.WriteFile(filepath.Join(dir, "ca"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600)
	for i, name := range []string{"gateway", "worker", "intruder"} {
		private, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)), DNSNames: []string{name}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
		cert, e := x509.CreateCertificate(rand.Reader, leaf, ca, &private.PublicKey, key)
		if e != nil {
			t.Fatal(e)
		}
		encoded, _ := x509.MarshalPKCS8PrivateKey(private)
		os.WriteFile(filepath.Join(dir, name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600)
		os.WriteFile(filepath.Join(dir, name+".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600)
	}
}
func config(t *testing.T, dir, name, server string, isServer bool) *tls.Config {
	t.Helper()
	c, e := TLSConfig(filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key"), filepath.Join(dir, "ca"), server, isServer)
	if e != nil {
		t.Fatal(e)
	}
	return c
}

type testRunner struct {
	calls              atomic.Int32
	enter              chan struct{}
	release            chan struct{}
	ignoreCancellation bool
}

func (r *testRunner) Invoke(ctx context.Context, _ string, _ executor.Request) (executor.Response, executor.Measurement, error) {
	r.calls.Add(1)
	if r.enter != nil {
		select {
		case r.enter <- struct{}{}:
		default:
		}
	}
	if r.release != nil && r.ignoreCancellation {
		<-r.release
	} else if r.release != nil {
		select {
		case <-ctx.Done():
			return executor.Response{}, executor.Measurement{}, ctx.Err()
		case <-r.release:
		}
	}
	return executor.Response{Response: abi.Response{Status: 200, Body: []byte("ok")}}, executor.Measurement{}, nil
}

type rig struct {
	cancel context.CancelFunc
	d      *Dispatcher
	w      *Worker
	r      *testRunner
	s      Snapshot
	client Client
	dir    string
}

func setup(t *testing.T) *rig { return setupSlots(t, 1) }
func setupSlots(t *testing.T, slots int) *rig {
	t.Helper()
	dir := t.TempDir()
	certificates(t, dir)
	cache, _ := NewCache(1, 16<<20)
	s := fixture(time.Now())
	s.SecurityUntil = time.Now().Add(20 * time.Second).UnixNano()
	if e := cache.Apply(s, time.Now()); e != nil {
		t.Fatal(e)
	}
	runner := &testRunner{}
	worker, e := NewWorker("worker", 1, cache, runner, slots)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() {
		done <- (Server{TLS: config(t, dir, "worker", "", true), Peer: "gateway", MaxConnections: 4, Timeout: time.Second, Handle: worker.Handle}).Serve(ctx, listener)
	}()
	t.Cleanup(func() { cancel(); <-done; worker.Close(context.Background()) })
	client := Client{Address: listener.Addr().String(), TLS: config(t, dir, "gateway", "worker", false), Timeout: time.Second}
	registry, e := NewRegistry(filepath.Join(dir, "registry"), []string{"worker"}, 5*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { registry.Close() })
	journal, e := OpenJournal(filepath.Join(dir, "journal"), 100)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { journal.Close() })
	d := &Dispatcher{Registry: registry, Journal: journal, Cache: cache, Clients: map[string]Client{"worker": client}}
	if e = d.Poll(context.Background(), "worker"); e != nil {
		t.Fatal(e)
	}
	return &rig{cancel, d, worker, runner, s, client, dir}
}
func invoke(t *testing.T, r *rig) (Attempt, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	_, a, e := r.d.Invoke(ctx, r.s, abi.Request{Method: "GET", EscapedPath: "/"})
	return a, e
}
func TestRemoteSuccessAndAfterExecuteLoss(t *testing.T) {
	r := setup(t)
	a, e := invoke(t, r)
	if e != nil || a.State != Succeeded || !a.DidStart || r.r.calls.Load() != 1 {
		t.Fatal(a, e)
	}
	r.w.afterExecute = func(conn net.Conn) { conn.Close() }
	a, e = invoke(t, r)
	if e != ErrUnknown || a.State != Unknown || !a.DidStart || r.r.calls.Load() != 2 {
		t.Fatal(a, e)
	}
	stored, e := r.d.Journal.Get(context.Background(), a.AttemptID)
	if e != nil || stored.State != Unknown {
		t.Fatal(stored, e)
	}
}
func TestRemoteFencesAndDuplicates(t *testing.T) {
	r := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	lease, e := r.d.Registry.Assign(time.Now(), time.Now().Add(time.Second))
	if e != nil {
		t.Fatal(e)
	}
	in := Execute{InvocationID: "logical", AttemptID: "attempt", Lease: lease, Binding: r.s.Binding(), Deadline: time.Now().Add(time.Second).UnixNano(), Remaining: int64(time.Second), Request: abi.Request{Method: "GET", EscapedPath: "/"}}
	call := func(in Execute) Reply {
		var reply Reply
		e := r.client.Exchange(ctx, Request{Version: Version, Operation: "execute", Execute: &in}, func(c net.Conn) error {
			if e := ReadFrame(c, &reply); e != nil {
				return e
			}
			if reply.State == Started {
				return ReadFrame(c, &reply)
			}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
		return reply
	}
	stale := in
	stale.InvocationID = "stale"
	stale.Lease.PID.Actor.Generation++
	if call(stale).State != Rejected {
		t.Fatal("stale pid")
	}
	stale = in
	stale.InvocationID = "generation"
	stale.Binding.Generation++
	if call(stale).State != Rejected {
		t.Fatal("generation")
	}
	stale = in
	stale.InvocationID = "expired"
	stale.Lease.Expires = time.Now().Add(-time.Second).UnixNano()
	if call(stale).State != Rejected {
		t.Fatal("lease")
	}
	stale = in
	stale.InvocationID = "deadline"
	stale.Remaining = 1
	if call(stale).State != Rejected {
		t.Fatal("deadline")
	}
	if call(in).State != Succeeded || call(in).State != Unknown || r.r.calls.Load() != 1 {
		t.Fatal("duplicated effect")
	}
}
func TestRemotePartitionBackpressureAndStaleResult(t *testing.T) {
	r := setup(t)
	r.r.enter = make(chan struct{}, 1)
	r.r.release = make(chan struct{})
	done := make(chan Attempt, 1)
	go func() { a, _ := invoke(t, r); done <- a }()
	<-r.r.enter
	a, e := invoke(t, r)
	if e == nil || a.State != Rejected {
		t.Fatal("backpressure", a, e)
	}
	// New worker epoch fences the old worker's otherwise valid completion.
	h := r.w.heartbeat()
	h.Epoch++
	if e = r.d.Registry.Apply(context.Background(), h, time.Now()); e != nil {
		t.Fatal(e)
	}
	close(r.r.release)
	a = <-done
	if a.State != Unknown {
		t.Fatal("stale result", a)
	}
	r.r.release = make(chan struct{})
	h = r.w.heartbeat()
	h.Epoch = 3
	r.d.Registry.Apply(context.Background(), h, time.Now())
	a, e = invoke(t, r)
	if e == nil || a.State != Rejected {
		t.Fatal("stale worker")
	}
}
func TestTLSIdentityVersionAndPartialFrames(t *testing.T) {
	r := setup(t)
	bad := r.client
	bad.TLS = config(t, r.dir, "intruder", "worker", false)
	if bad.Exchange(context.Background(), Request{Version: Version, Operation: "heartbeat"}, func(c net.Conn) error { var reply Reply; return ReadFrame(c, &reply) }) == nil {
		t.Fatal("unauthorized SAN")
	}
	if r.client.Exchange(context.Background(), Request{Version: Version + 1, Operation: "heartbeat"}, func(c net.Conn) error { var reply Reply; return ReadFrame(c, &reply) }) == nil {
		t.Fatal("version skew")
	}
	c, e := r.client.dial(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	c.Write([]byte{0, 0, 0, 50, '{'})
	c.Close()
	if e = r.d.Poll(context.Background(), "worker"); e != nil {
		t.Fatal("partial frame poisoned service", e)
	}
}

func TestDrainRetriesAndPartitionExpiry(t *testing.T) {
	r := setup(t)
	for i := 0; i < 2; i++ {
		var reply Reply
		e := r.client.Exchange(context.Background(), Request{Version: Version, Operation: "drain", Epoch: 1}, func(c net.Conn) error { return ReadFrame(c, &reply) })
		if e != nil || reply.Heartbeat == nil || !reply.Heartbeat.Draining {
			t.Fatal(reply, e)
		}
	}
	if e := r.d.Poll(context.Background(), "worker"); e != nil {
		t.Fatal(e)
	}
	a, e := invoke(t, r)
	if e != ErrUnavailable || a.State != Rejected || r.r.calls.Load() != 0 {
		t.Fatal(a, e)
	}
	other := setup(t)
	if _, e = other.d.Registry.Assign(time.Now().Add(6*time.Second), time.Now().Add(8*time.Second)); e != ErrUnavailable {
		t.Fatal("partition did not expire membership", e)
	}
}

func TestCancelledAdapterRetainsCapacityUntilActualReturn(t *testing.T) {
	r := setup(t)
	r.r.enter = make(chan struct{}, 1)
	r.r.release = make(chan struct{})
	r.r.ignoreCancellation = true
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	done := make(chan Attempt, 1)
	go func() { _, a, _ := r.d.Invoke(ctx, r.s, abi.Request{Method: "GET", EscapedPath: "/"}); done <- a }()
	<-r.r.enter
	cancel()
	a := <-done
	if a.State != Unknown {
		t.Fatal(a)
	}
	r.w.mu.Lock()
	active := r.w.active
	r.w.mu.Unlock()
	if active != 1 || r.w.actors.Stats().Waiters != 1 {
		t.Fatal("released live adapter capacity")
	}
	_, e := invoke(t, r)
	if e == nil {
		t.Fatal("unbounded extra adapter admitted")
	}
	close(r.r.release)
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		r.w.mu.Lock()
		active = r.w.active
		r.w.mu.Unlock()
		if active == 0 && r.w.actors.Stats().Waiters == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("waiter not reclaimed after adapter returned")
}
func TestExpiredWorkerSecurityGrantNeverStarts(t *testing.T) {
	r := setup(t)
	cache, _ := NewCache(1, 16<<20)
	s := r.s
	s.SecurityUntil = time.Now().Add(200 * time.Millisecond).UnixNano()
	if e := cache.Apply(s, time.Now()); e != nil {
		t.Fatal(e)
	}
	r.w.Cache = cache
	time.Sleep(120 * time.Millisecond)
	a, e := invoke(t, r)
	if e == nil || a.State != Rejected || a.DidStart || r.r.calls.Load() != 0 {
		t.Fatal(a, e)
	}
}
func TestRouteChangePreservesPinnedResult(t *testing.T) {
	r := setup(t)
	r.r.enter = make(chan struct{}, 1)
	r.r.release = make(chan struct{})
	done := make(chan Attempt, 1)
	go func() { a, _ := invoke(t, r); done <- a }()
	<-r.r.enter
	s := r.s
	s.Generation++
	if e := r.d.Cache.Apply(s, time.Now()); e != nil {
		t.Fatal(e)
	}
	close(r.r.release)
	a := <-done
	if a.State != Succeeded || !a.DidStart || r.r.calls.Load() != 1 {
		t.Fatal(a)
	}
}

func TestPartialFrameDeadlineReleasesConnectionSlot(t *testing.T) {
	r := setup(t)
	c, e := r.client.dial(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.Write([]byte{0, 0, 0, 50, '{'})
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var b [1]byte
	if _, e = c.Read(b[:]); e == nil {
		t.Fatal("partial frame was not closed")
	}
	if e = r.d.Poll(context.Background(), "worker"); e != nil {
		t.Fatal("slot unavailable after frame deadline", e)
	}
}

func TestUnknownExecutionRetainsActualMemoryReservation(t *testing.T) {
	for _, policy := range []placement.Policy{placement.RoundRobin, placement.LeastLoaded, placement.CapacityAware} {
		t.Run(string(policy), func(t *testing.T) {
			r := setupSlots(t, 3)
			if err := r.d.Registry.ConfigurePlacement(policy, []placement.Candidate{{ID: "worker", Tenant: r.s.Tenant, Region: "local", Runtime: "v1", Slots: 3, MemoryAvailable: 768, MemoryPerSlot: 256}}); err != nil {
				t.Fatal(err)
			}
			r.d.Placement = placement.Request{Tenant: r.s.Tenant, Region: "local", Runtime: "v1", MemoryBytes: 512}
			// Definitive success releases bytes as well as the lease's slot.
			if a, err := invoke(t, r); err != nil || a.State != Succeeded {
				t.Fatal(a, err)
			}
			r.w.afterExecute = func(conn net.Conn) { conn.Close() }
			unknown, err := invoke(t, r)
			if err != ErrUnknown || unknown.State != Unknown || r.r.calls.Load() != 2 {
				t.Fatal(unknown, err, r.r.calls.Load())
			}
			// Even a new heartbeat after the worker completed cannot resolve an unknown
			// attempt or shrink its reservation to the 256-byte slot estimate.
			if err := r.d.Poll(context.Background(), "worker"); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			req := r.d.Placement
			if _, err := r.d.Registry.AssignFor(now, now.Add(time.Second), req); err != ErrUnavailable {
				t.Fatal("unknown bytes freed", err)
			}
			req.MemoryBytes = 256
			small, err := r.d.Registry.AssignFor(now, now.Add(time.Second), req)
			if err != nil {
				t.Fatal("remaining bytes unavailable", err)
			}
			r.d.Registry.Release(small)
			req.MemoryBytes = 768
			expires := time.Unix(0, unknown.Lease.Expires)
			full, err := r.d.Registry.AssignFor(expires, expires.Add(time.Second), req)
			if err != nil {
				t.Fatal("unknown expiry did not release", err)
			}
			r.d.Registry.Release(full)
		})
	}
}
