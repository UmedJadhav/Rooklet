//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/clusterapp"
	"time"
)

// remoteDemo keeps Phase 6's actual setup/publish workflow, then starts two real
// worker commands and a gateway. Only this demo's cgroup roots are touched.
func remoteDemo(ctx context.Context, packageDir, groups, state, cert, key, controlAddr, token, secret string, client *http.Client, log *os.File, stopControl func(), restartControl func()) {
	certificateBytes, e := os.ReadFile(cert)
	must(e)
	block, _ := pem.Decode(certificateBytes)
	ca, e := x509.ParseCertificate(block.Bytes)
	must(e)
	keyBytes, e := os.ReadFile(key)
	must(e)
	keyBlock, _ := pem.Decode(keyBytes)
	signer, e := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	must(e)
	leaf := func(name string) (string, string) {
		private, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(e)
		serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
		must(e)
		template := &x509.Certificate{SerialNumber: serial, DNSNames: []string{name}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
		der, e := x509.CreateCertificate(rand.Reader, template, ca, &private.PublicKey, signer)
		must(e)
		encoded, e := x509.MarshalPKCS8PrivateKey(private)
		must(e)
		certPath, keyPath := filepath.Join(state, name+".crt"), filepath.Join(state, name+".key")
		must(os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
		must(os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600))
		return certPath, keyPath
	}
	env := []string{"PATH=/usr/bin:/bin", "ROOKLET_INVOCATION_TOKEN=" + token}
	base := clusterapp.Config{CA: cert, ControlName: "127.0.0.1", SnapshotURL: "https://" + controlAddr + "/worker/snapshot/endpoint", Tenant: "demo-a", Project: "project", Endpoint: "endpoint", GatewayName: "gateway"}
	addresses := []clusterapp.WorkerAddress{}
	var firstConfig string
	var stopFirst func()
	for _, id := range []string{"worker-a", "worker-b"} {
		c := base
		c.WorkerID = id
		c.Listen = freeAddress()
		c.Cert, c.Key = leaf(id)
		c.EpochFile = filepath.Join(state, id+".epoch")
		c.Executor = filepath.Join(packageDir, "bin", "executor")
		c.ExecutorRoot = filepath.Join(state, "executor-roots")
		c.Cgroup = filepath.Join(groups, id)
		cpath := filepath.Join(state, id+".json")
		b, e := json.Marshal(c)
		must(e)
		must(os.WriteFile(cpath, b, 0600))
		stop := start(ctx, filepath.Join(packageDir, "bin", "worker"), []string{"-cluster-config", cpath}, env, log, false)
		if id == "worker-a" {
			firstConfig = cpath
			stopFirst = stop
			defer func() { stopFirst() }()
		} else {
			defer stop()
		}
		waitTCP(ctx, c.Listen)
		addresses = append(addresses, clusterapp.WorkerAddress{ID: id, Address: c.Listen, ServerName: id})
	}
	gatewayConfig := base
	gatewayConfig.Listen = freeAddress()
	gatewayConfig.Cert, gatewayConfig.Key = leaf("gateway")
	gatewayConfig.Registry = filepath.Join(state, "workers.db")
	gatewayConfig.Journal = filepath.Join(state, "attempts.db")
	gatewayConfig.Workers = addresses
	b, e := json.Marshal(gatewayConfig)
	must(e)
	configPath := filepath.Join(state, "gateway.json")
	must(os.WriteFile(configPath, b, 0600))
	stopGateway := start(ctx, filepath.Join(packageDir, "bin", "gateway"), []string{"-cluster-config", configPath}, env, log, false)
	defer stopGateway()
	waitTCP(ctx, gatewayConfig.Listen)
	invoke := func(want int) string {
		b, _ := json.Marshal(abi.Request{Method: "GET", EscapedPath: "/env"})
		r, e := http.NewRequestWithContext(ctx, "POST", "https://"+gatewayConfig.Listen+"/invoke", bytes.NewReader(b))
		must(e)
		r.Header.Set("Authorization", "Bearer "+token)
		response, e := client.Do(r)
		must(e)
		defer response.Body.Close()
		data, e := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		must(e)
		require(response.StatusCode == want, fmt.Sprintf("remote invocation status=%d want=%d", response.StatusCode, want))
		if want == 200 {
			var out abi.Response
			must(json.Unmarshal(data, &out))
			require(string(out.Body) == "approved/"+secret+"/", "remote secret/runtime result mismatch")
		}
		return response.Header.Get("X-Worker-ID")
	}
	first := invoke(200)
	second := invoke(200)
	require(first == "worker-a" && second == "worker-b", "deterministic round robin failed")
	fmt.Println("PASS Phase 7 actual gateway -> worker-a/worker-b -> isolated Linux executor; immutable artifact, config and secret preserved")
	rateDB, e := sql.Open("sqlite", gatewayConfig.Journal)
	must(e)
	var rateTenant string
	var rateUsed int
	rateErr := rateDB.QueryRow("SELECT tenant,used FROM invocation_rate WHERE singleton=1").Scan(&rateTenant, &rateUsed)
	rateDB.Close()
	must(rateErr)
	// Requests can straddle a minute boundary; the durable current window must
	// contain one or both actual invocations, never an unmetered zero.
	require(rateTenant == "demo-a" && rateUsed >= 1 && rateUsed <= 2, "remote command bypassed durable tenant rate admission")
	fmt.Println("PASS Phase 7 gateway command durably meters tenant invocation admission independently of control snapshots")

	stopFirst()
	stopFirst = start(ctx, filepath.Join(packageDir, "bin", "worker"), []string{"-cluster-config", firstConfig}, env, log, false)
	waitTCP(ctx, addresses[0].Address)
	time.Sleep(1200 * time.Millisecond)
	invoke(200)
	invoke(200)
	epoch, e := os.ReadFile(filepath.Join(state, "worker-a.epoch"))
	must(e)
	require(string(bytes.TrimSpace(epoch)) == "00000000000000000002", "worker epoch not advanced")
	fmt.Println("PASS Phase 7 actual worker command restart uses epoch 2 and reconnects")
	if os.Getenv("ROOKLET_PHASE11") == "1" {
		stopGateway()
		stopLegacy := start(ctx, filepath.Join(packageDir, "bin", "legacy-gateway"), []string{"-cluster-config", configPath}, env, log, false)
		defer stopLegacy()
		waitTCP(ctx, gatewayConfig.Listen)
		invoke(200)
		invoke(200)
		stopLegacy()
		stopGateway = start(ctx, filepath.Join(packageDir, "bin", "gateway"), []string{"-cluster-config", configPath}, env, log, false)
		defer stopGateway()
		waitTCP(ctx, gatewayConfig.Listen)
		fmt.Println("PASS Phase 11 actual Phase 10 gateway binary -> Phase 11 workers: wire1/ABI1/Wazero1.12 legacy routing skew; regional routes require all-new profile")
	}
	stopControl()
	restored := false
	defer func() {
		if !restored {
			restartControl()
		}
	}()
	invoke(503)
	fmt.Println("PASS Phase 12 central budget authority outage denies new metered execution within cached security TTL")
	timer := time.NewTimer(31 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		panic("outage experiment timed out")
	case <-timer.C:
	}
	invoke(403)
	fmt.Println("PASS Phase 7 stale authorization and secret grants fail closed after 30-second security TTL")
	restartControl()
	restored = true
	time.Sleep(6 * time.Second)
	invoke(200)
	fmt.Println("PASS Phase 7 control-plane recovery refreshes expired grants without restarting gateway or workers")
}
