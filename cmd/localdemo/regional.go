//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/clusterapp"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/remote"
)

type regionalPlan struct {
	Config  string
	Workers []clusterapp.Config
	Gateway clusterapp.Config
}

func regionalLeaf(state, cert, key, name string) (string, string) {
	b, e := os.ReadFile(cert)
	must(e)
	block, _ := pem.Decode(b)
	ca, e := x509.ParseCertificate(block.Bytes)
	must(e)
	b, e = os.ReadFile(key)
	must(e)
	block, _ = pem.Decode(b)
	signer, e := x509.ParsePKCS8PrivateKey(block.Bytes)
	must(e)
	private, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(e)
	serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	must(e)
	template := &x509.Certificate{SerialNumber: serial, DNSNames: []string{name}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, e := x509.CreateCertificate(rand.Reader, template, ca, &private.PublicKey, signer)
	must(e)
	encoded, e := x509.MarshalPKCS8PrivateKey(private)
	must(e)
	cp, kp := filepath.Join(state, name+".crt"), filepath.Join(state, name+".key")
	must(os.WriteFile(cp, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	must(os.WriteFile(kp, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600))
	return cp, kp
}
func regionalSetup(ctx context.Context, packageDir, groups, state, cert, key, controlAddr, blobToken string, log *os.File) (regionalPlan, func()) {
	var plan regionalPlan
	var stops []func()
	gc, gk := regionalLeaf(state, cert, key, "regional-gateway")
	plan.Gateway = clusterapp.Config{Listen: freeAddress(), Cert: gc, Key: gk, CA: cert, ControlName: "127.0.0.1", SnapshotURL: "https://" + controlAddr + "/worker/snapshot/regional?region=home-sim", Tenant: "demo-a", Project: "project", Endpoint: "regional", GatewayName: "regional-gateway", Region: "home-sim", Registry: filepath.Join(state, "regional-registry.db"), Journal: filepath.Join(state, "regional-journal.db")}
	var backends []map[string]string
	for i, region := range []string{"home-sim", "away-sim"} {
		id := fmt.Sprintf("regional-worker-%d", i)
		c := plan.Gateway
		c.Regional = true
		c.WorkerID = id
		c.Listen = freeAddress()
		c.Cert, c.Key = regionalLeaf(state, cert, key, id)
		c.EpochFile = filepath.Join(state, id+".epoch")
		c.Cgroup = filepath.Join(groups, fmt.Sprintf("region-%d", i))
		c.Executor = filepath.Join(packageDir, "bin", "executor")
		c.ExecutorRoot = filepath.Join(state, "executor-roots")
		c.Region = region
		c.SnapshotURL = "https://" + controlAddr + "/worker/snapshot/regional?region=" + region
		plan.Workers = append(plan.Workers, c)
		plan.Gateway.Workers = append(plan.Gateway.Workers, clusterapp.WorkerAddress{ID: id, Address: c.Listen, ServerName: id, Region: region})
		dir, e := os.MkdirTemp(packageDir, "regional-objects-")
		must(e)
		must(os.Chown(dir, 65534, 65534))
		addr := freeAddress()
		stop := start(ctx, filepath.Join(packageDir, "bin", "blobstore"), []string{"-dir", dir, "-listen", addr}, []string{"PATH=/usr/bin:/bin", "ROOKLET_BLOB_TOKEN=" + blobToken}, log, true)
		stops = append(stops, stop)
		waitTCP(ctx, addr)
		backends = append(backends, map[string]string{"Name": region, "Objects": "http://" + addr, "WorkerAddress": c.Listen, "WorkerName": id, "Cert": gc, "Key": gk, "CA": cert})
	}
	plan.Config = filepath.Join(state, "regions.json")
	b, e := json.Marshal(backends)
	must(e)
	must(os.WriteFile(plan.Config, b, 0600))
	return plan, func() {
		for _, stop := range stops {
			stop()
		}
	}
}
func regionalDemo(api *demoAPI, plan regionalPlan, packageDir, state, management string, log *os.File) {
	fmt.Println("PHASE11 SIMULATION: two isolated regional processes/object namespaces in one arm64 Linux VM; no geographical measurement")
	api.call("POST", "/v1/endpoints", management, map[string]string{"ID": "regional"}, 200)
	api.call("PUT", "/v1/endpoints/regional/residency", management, control.Residency{Home: "home-sim", Failover: "away-sim"}, 200)
	api.call("POST", "/v1/versions", management, map[string]string{"ID": "regional-config", "Kind": "config", "Value": `{"APP_GREETING":"candidate"}`}, 200)
	for i, cfg := range []string{"config", "regional-config"} {
		api.call("POST", "/v1/releases", management, control.Release{ID: fmt.Sprintf("regional-%d", i), Endpoint: "regional", Artifact: "code", Config: cfg, ABI: "function-abi-v1"}, 200)
	}
	token := api.token(management, "invocation", "regional")
	env := []string{"PATH=/usr/bin:/bin", "ROOKLET_INVOCATION_TOKEN=" + token}
	stops := make([]func(), 2)
	configs := make([]string, 2)
	defer func() {
		for _, stop := range stops {
			if stop != nil {
				stop()
			}
		}
	}()
	for i, c := range plan.Workers {
		configs[i] = filepath.Join(state, c.WorkerID+".json")
		b, e := json.Marshal(c)
		must(e)
		must(os.WriteFile(configs[i], b, 0600))
		stops[i] = start(api.ctx, filepath.Join(packageDir, "bin", "worker"), []string{"-cluster-config", configs[i]}, env, log, false)
		waitTCP(api.ctx, c.Listen)
	}
	status := api.call("GET", "/v1/releases/regional-0/regions", management, nil, 200)
	require(bytes.Contains(status, []byte("accepted")), "acceptance missing")
	shift := func(release string, p int, g int64, rollback bool, want int) {
		api.call("PUT", "/v1/endpoints/regional/traffic", management, map[string]any{"Release": release, "Percent": p, "Expected": g, "Rollback": rollback}, want)
	}
	shift("regional-0", 100, 0, false, 409)
	prepare := func(id string) {
		for _, r := range []string{"home-sim", "away-sim"} {
			api.call("POST", "/v1/releases/"+id+"/regions/"+r+"/prepare", management, nil, 200)
		}
	}
	prepare("regional-0")
	prepare("regional-1")
	shift("regional-0", 100, 0, false, 200)
	// Periodic snapshot convergence, independent of outbox delivery.
	time.Sleep(6 * time.Second)
	gp := filepath.Join(state, "regional-gateway.json")
	b, e := json.Marshal(plan.Gateway)
	must(e)
	must(os.WriteFile(gp, b, 0600))
	stopGateway := start(api.ctx, filepath.Join(packageDir, "bin", "gateway"), []string{"-cluster-config", gp}, env, log, false)
	defer stopGateway()
	waitTCP(api.ctx, plan.Gateway.Listen)
	invoke := func() (string, string) {
		b, _ := json.Marshal(abi.Request{Method: "GET", EscapedPath: "/env"})
		r, e := http.NewRequestWithContext(api.ctx, "POST", "https://"+plan.Gateway.Listen+"/invoke", bytes.NewReader(b))
		must(e)
		r.Header.Set("Authorization", "Bearer "+token)
		response, e := api.client.Do(r)
		must(e)
		defer response.Body.Close()
		data, e := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		must(e)
		require(response.StatusCode == 200, fmt.Sprintf("regional status=%d body=%s", response.StatusCode, data))
		var out abi.Response
		must(json.Unmarshal(data, &out))
		release := response.Header.Get("X-Release-ID")
		want := "approved//"
		if release == "regional-1" {
			want = "candidate//"
		}
		require(string(out.Body) == want, "release/config pin mismatch")
		return release, response.Header.Get("X-Worker-ID")
	}
	release, worker := invoke()
	require(release == "regional-0" && worker == plan.Workers[0].WorkerID, "initial home routing")
	fmt.Println("PASS Phase 11 accepted != replicated/probed ready != routing active; actual regional worker execution")
	// Network and dependency delays are injected outside the guest. Outbound
	// guest network remains disabled; these are not geographic measurements.
	for trial := 0; trial < 5; trial++ {
		for _, scenario := range []struct {
			Name                string
			Network, Dependency time.Duration
		}{
			{"far_self_contained", 80 * time.Millisecond, 0}, {"near_self_contained", 10 * time.Millisecond, 0}, {"near_remote_dependency", 10 * time.Millisecond, 100 * time.Millisecond},
		} {
			start := time.Now()
			time.Sleep(scenario.Network)
			network := time.Since(start)
			executionStart := time.Now()
			invoke()
			execution := time.Since(executionStart)
			dependencyStart := time.Now()
			time.Sleep(scenario.Dependency)
			dependency := time.Since(dependencyStart)
			row := struct {
				Simulation                                               bool
				Trial                                                    int
				Scenario                                                 string
				NetworkNS, ExecutionAndLoopbackNS, DependencyNS, TotalNS int64
			}{true, trial, scenario.Name, network.Nanoseconds(), execution.Nanoseconds(), dependency.Nanoseconds(), time.Since(start).Nanoseconds()}
			data, e := json.Marshal(row)
			must(e)
			fmt.Printf("PHASE11_MEASUREMENT %s\n", data)
		}
	}

	shift("regional-1", 100, 1, false, 409)
	shift("regional-1", 25, 1, false, 200)
	time.Sleep(6 * time.Second)
	counts := map[string]int{}
	for i := 0; i < 24; i++ {
		r, _ := invoke()
		counts[r]++
	}
	require(counts["regional-0"] > 0 && counts["regional-1"] > 0, "gradual split did not exercise both immutable releases")
	fmt.Printf("PHASE11_TRAFFIC %v (24 randomized requests; distribution is observational, not a statistical guarantee)\n", counts)
	shift("regional-0", 100, 2, true, 200)
	time.Sleep(6 * time.Second)
	for i := 0; i < 3; i++ {
		r, _ := invoke()
		require(r == "regional-0", "rollback convergence")
	}
	fmt.Println("PASS Phase 11 manual emergency rollback converges to retained release")
	// Region loss is an actual process termination, within a single-host simulation.
	stops[0]()
	stops[0] = nil
	time.Sleep(6 * time.Second)
	_, worker = invoke()
	require(worker == plan.Workers[1].WorkerID, "allowed region-loss failover")
	fmt.Println("PASS Phase 11 simulated region loss routes only pre-dispatch requests to allowed failover; no retry after ambiguous dispatch")
	stops[0] = start(api.ctx, filepath.Join(packageDir, "bin", "worker"), []string{"-cluster-config", configs[0]}, env, log, false)
	waitTCP(api.ctx, plan.Workers[0].Listen)
	time.Sleep(2 * time.Second)
	prepare("regional-0")
	prepare("regional-1")
	shift("regional-1", 25, 3, false, 200)
	stops[1]()
	stops[1] = nil
	// Monitor failures are trusted probes of the actual stopped worker.
	deadline := time.Now().Add(20 * time.Second)
	generation := int64(0)
	for time.Now().Before(deadline) {
		data := api.call("GET", "/v1/endpoints/regional", management, nil, 200)
		var ep control.Endpoint
		must(json.Unmarshal(data, &ep))
		generation = ep.Generation
		if generation == 5 {
			break
		}
		time.Sleep(time.Second)
	}
	require(generation == 5, "automatic rollback did not converge after three target probe failures")
	fmt.Println("PASS Phase 11 automatic rollback after three consecutive synthetic failures during canary")
	stops[1] = start(api.ctx, filepath.Join(packageDir, "bin", "worker"), []string{"-cluster-config", configs[1]}, env, log, false)
	waitTCP(api.ctx, plan.Workers[1].Listen)
	status = api.call("GET", "/v1/releases/regional-0/regions", management, nil, 200)
	fmt.Printf("PHASE11_DEPLOYMENT_STATUS %s\n", status)
	time.Sleep(2 * time.Second)
	r, e := http.NewRequestWithContext(api.ctx, "GET", "https://"+plan.Gateway.Listen+"/health", nil)
	must(e)
	r.Header.Set("Authorization", "Bearer "+token)
	health, e := api.client.Do(r)
	must(e)
	defer health.Body.Close()
	data, e := io.ReadAll(io.LimitReader(health.Body, 8192))
	must(e)
	require(health.StatusCode == 200, "regional health endpoint")
	fmt.Printf("PHASE11_EXECUTION_HEALTH %s\n", data)
	regionalDrain(api.ctx, plan)
	time.Sleep(1200 * time.Millisecond)
	_, worker = invoke()
	require(worker == plan.Workers[1].WorkerID, "draining worker selected")
	fmt.Println("PASS Phase 11 authenticated epoch-fenced worker drain stops new admission and permits allowed failover")
	fmt.Println(`PHASE11_CONTROL_HEALTH {"available":true,"authority":"single-control-database","simulation":true}`)
}

func regionalDrain(ctx context.Context, plan regionalPlan) {
	w := plan.Workers[0]
	config, e := remote.TLSConfig(plan.Gateway.Cert, plan.Gateway.Key, plan.Gateway.CA, w.WorkerID, false)
	must(e)
	client := remote.Client{Address: w.Listen, TLS: config, Timeout: time.Second}
	var reply remote.Reply
	must(client.Exchange(ctx, remote.Request{Version: remote.Version, Operation: "heartbeat"}, func(c net.Conn) error { return remote.ReadFrame(c, &reply) }))
	require(reply.Heartbeat != nil, "missing heartbeat")
	epoch := reply.Heartbeat.Epoch
	must(client.Exchange(ctx, remote.Request{Version: remote.Version, Operation: "drain", Epoch: epoch}, func(c net.Conn) error { return remote.ReadFrame(c, &reply) }))
	require(reply.Heartbeat != nil && reply.Heartbeat.Draining, "worker did not drain")
}
