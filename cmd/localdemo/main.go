//go:build linux

// localdemo runs actual command entrypoints inside a dedicated local Linux VM.
// It creates no cloud resources and never emits generated credentials or secrets.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/demodiag"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/secrets"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "--diagnostics" {
		_ = json.NewEncoder(os.Stdout).Encode(demodiag.Scoped(os.Args[2]))
		return
	}
	if err := demo(); err != nil {
		fmt.Fprintln(os.Stderr, "LOCAL MOCK DEMO FAILED:", err)
		os.Exit(1)
	}
}
func require(ok bool, message string) {
	if !ok {
		panic(message)
	}
}
func must(err error) {
	if err != nil {
		panic(err)
	}
}
func demo() (err error) {
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("%v", failure)
		}
	}()
	require(os.Geteuid() == 0 && len(os.Args) == 3, "requires Linux VM root, package directory and dedicated cgroup root")
	packageDir, groups := os.Args[1], os.Args[2]
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	demoLimit := 2 * time.Minute
	if os.Getenv("ROOKLET_PHASE11") == "1" {
		demoLimit = 4 * time.Minute
	}
	ctx, deadline := context.WithTimeout(ctx, demoLimit)
	defer deadline()
	state, e := os.MkdirTemp(packageDir, "state-")
	must(e)
	defer os.RemoveAll(state)
	// Private metadata, keys and logs stay behind a0700 directory. Blob storage
	// is a separate nobody-owned directory under the nonsecret package directory.
	objectDir, e := os.MkdirTemp(packageDir, "objects-")
	must(e)
	defer os.RemoveAll(objectDir)
	must(os.Chown(objectDir, 65534, 65534))
	log, e := os.OpenFile(filepath.Join(state, "services.log"), os.O_CREATE|os.O_WRONLY, 0600)
	must(e)
	defer log.Close()
	// Retain bounded service diagnostics before private demo state is removed,
	// including on a failed assertion. Services never log credential values.
	defer func() {
		file, readErr := os.Open(log.Name())
		if readErr != nil {
			return
		}
		defer file.Close()
		info, readErr := file.Stat()
		if readErr != nil {
			return
		}
		if info.Size() > 32<<10 {
			_, _ = file.Seek(info.Size()-(32<<10), io.SeekStart)
		}
		fmt.Fprintln(os.Stderr, "OWNED SERVICE LOG TAIL")
		_, _ = io.Copy(os.Stderr, io.LimitReader(file, 32<<10))
	}()
	key := make([]byte, 32)
	_, e = rand.Read(key)
	must(e)
	defer clear(key)
	owner, viewer, other := rand.Text()+rand.Text(), rand.Text()+rand.Text(), rand.Text()+rand.Text()
	blobToken := rand.Text() + rand.Text()
	secret := rand.Text()
	identities, e := json.Marshal(map[string]string{owner: "demo-owner", viewer: "demo-viewer", other: "demo-other"})
	must(e)
	env := []string{"PATH=/usr/bin:/bin", "ROOKLET_BLOB_TOKEN=" + blobToken, "ROOKLET_MOCK_IDENTITIES=" + string(identities), "ROOKLET_MOCK_KEY=" + hex.EncodeToString(key)}
	binary := func(name string) string { return filepath.Join(packageDir, "bin", name) }
	objectAddr, controlAddr := freeAddress(), freeAddress()
	stopBlob := start(ctx, binary("blobstore"), []string{"-dir", objectDir, "-listen", objectAddr}, []string{"PATH=/usr/bin:/bin", "ROOKLET_BLOB_TOKEN=" + blobToken}, log, true)
	defer stopBlob()
	waitTCP(ctx, objectAddr)
	cert, keyFile, roots := certificate(state)
	for _, tenant := range []string{"demo-a", "demo-b"} {
		subject := "demo-owner"
		if tenant == "demo-b" {
			subject = "demo-other"
		}
		command := exec.CommandContext(ctx, binary("identityadmin"), "-identity-db", filepath.Join(state, "identity.db"), "-metadata-db", filepath.Join(state, "meta.db"), "-issuer", identity.MockIssuer, "-subject", subject, "-tenant", tenant, "-project", "project")
		command.Env = []string{"PATH=/usr/bin:/bin"}
		command.Stdout = log
		command.Stderr = log
		must(command.Run())
	}
	args := []string{"-local-mock", "-db", filepath.Join(state, "meta.db"), "-routes", filepath.Join(state, "routes.db"), "-identity-db", filepath.Join(state, "identity.db"), "-listen", controlAddr, "-objects", "http://" + objectAddr, "-validator", binary("validator"), "-cgroup", filepath.Join(groups, "validator"), "-executor", binary("executor"), "-executor-cgroup", filepath.Join(groups, "executor"), "-executor-root", filepath.Join(state, "executor-roots"), "-tls-cert", cert, "-tls-key", keyFile, "-worker-ca", cert}
	var regional regionalPlan
	if os.Getenv("ROOKLET_PHASE11") == "1" {
		var cleanup func()
		regional, cleanup = regionalSetup(ctx, packageDir, groups, state, cert, keyFile, controlAddr, blobToken, log)
		defer cleanup()
		args = append(args, "-regions", regional.Config)
	}
	stopControl := start(ctx, binary("controlplane"), args, env, log, false)
	defer func() { stopControl() }()
	waitTCP(ctx, controlAddr)
	client := &http.Client{Timeout: 35 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}}
	defer client.CloseIdleConnections()
	api := demoAPI{ctx: ctx, client: client, url: "https://" + controlAddr, tenant: "demo-a", groups: groups}
	fmt.Println("LOCAL MOCK DEMO: VM-native commands; mock identities/key; real TLS, validator and isolated Linux executor")
	api.call("GET", "/v1/endpoints", owner, nil, 200)
	api.call("GET", "/v1/endpoints", "unconfigured", nil, 404)
	api.call("GET", "/v1/endpoints", other, nil, 404)
	api.call("PUT", "/v1/members", owner, map[string]string{"Subject": "demo-viewer", "Role": "viewer"}, 200)
	api.call("GET", "/v1/endpoints", viewer, nil, 200)
	api.call("POST", "/v1/endpoints", viewer, map[string]string{"ID": "forbidden"}, 404)
	management := api.token(owner, "management", "")
	fmt.Println("PASS identity subjects, live membership, viewer denial and scoped management token")
	api.call("POST", "/v1/endpoints", management, map[string]string{"ID": "endpoint"}, 200)
	api.call("POST", "/v1/versions", management, map[string]string{"ID": "config", "Kind": "config", "Value": `{"APP_GREETING":"approved"}`}, 200)
	api.call("POST", "/v1/secrets", management, map[string]string{"ID": "secret-v1", "Name": "SECRET_API_KEY", "Value": secret}, 200)
	data, e := os.ReadFile(filepath.Join(packageDir, "artifacts", "hostile.wasm"))
	must(e)
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	api.call("POST", "/v1/artifacts", management, map[string]any{"ID": "code", "Kind": "code", "Digest": digest, "Size": len(data)}, 200)
	api.call("PUT", "/v1/artifacts/code/bytes", management, data, 200)
	api.call("POST", "/v1/artifacts/code/finalize", management, nil, 200)
	api.call("POST", "/v1/releases", management, control.Release{ID: "release", Endpoint: "endpoint", Artifact: "code", Config: "config", Secrets: []string{"secret-v1"}, ABI: "function-abi-v1"}, 200)
	api.call("PUT", "/v1/endpoints/endpoint/active", management, map[string]any{"Release": "release", "Expected": 0}, 200)
	fmt.Println("PASS artifact upload, real validation, config, bound mock-encrypted secret and immutable publish")
	invoke := api.token(management, "invocation", "endpoint")
	for i := 0; i < 2; i++ {
		result := api.call("POST", "/v1/invoke/endpoint", invoke, abi.Request{Method: "GET", EscapedPath: "/env"}, 200)
		var out abi.Response
		must(json.Unmarshal(result, &out))
		require(string(out.Body) == "approved/"+secret+"/", "invocation config/secret isolation failed")
	}
	api.call("GET", "/v1/endpoints", invoke, nil, 404)
	// Examine only our own temporary store to verify persisted ciphertext and its
	// binding; the public workflow above exercised the real selected mock adapter.
	db, e := sql.Open("sqlite", filepath.Join(state, "meta.db"))
	must(e)
	defer db.Close()
	var stored string
	must(db.QueryRow("SELECT value FROM versions WHERE tenant='demo-a' AND id='secret-v1'").Scan(&stored))
	require(!bytes.Contains([]byte(stored), []byte(secret)), "secret plaintext persisted")
	var record struct{ Ciphertext []byte }
	must(json.Unmarshal([]byte(stored), &record))
	mock, e := secrets.NewMock(key)
	must(e)
	_, e = mock.Decrypt(ctx, secrets.Binding{Tenant: "demo-b", Project: "project", Version: "secret-v1", Name: "SECRET_API_KEY"}, record.Ciphertext)
	require(errors.Is(e, secrets.ErrUnavailable), "wrong secret binding accepted")
	fmt.Println("PASS HTTPS invocation, warm reuse, secret ciphertext at rest and wrong-binding denial")
	stopControl()
	wrongEnv := append([]string(nil), env...)
	wrongEnv[len(wrongEnv)-1] = "ROOKLET_MOCK_KEY=" + hex.EncodeToString(make([]byte, 32))
	wrongCtx, wrongCancel := context.WithTimeout(ctx, 5*time.Second)
	wrong := exec.CommandContext(wrongCtx, binary("controlplane"), args...)
	wrong.Env = wrongEnv
	wrong.Stdout = log
	wrong.Stderr = log
	wrongErr := wrong.Run()
	require(wrongErr != nil && wrongCtx.Err() == nil, "changed mock key did not fail startup")
	wrongCancel()
	stopControl = start(ctx, binary("controlplane"), args, env, log, false)
	waitTCP(ctx, controlAddr)
	result := api.call("POST", "/v1/invoke/endpoint", invoke, abi.Request{Method: "GET", EscapedPath: "/env"}, 200)
	var out abi.Response
	must(json.Unmarshal(result, &out))
	require(string(out.Body) == "approved/"+secret+"/", "same-key restart lost secret")
	fmt.Println("PASS actual command restart preserves local secret; changed key refuses existing store")
	api.call("POST", "/v1/invoke/endpoint", invoke, abi.Request{Method: "GET", EscapedPath: "/secret-log"}, 200)
	for _, path := range []string{"/v1/logs", "/v1/metrics", "/v1/secrets/audit"} {
		result := api.call("GET", path, management, nil, 200)
		require(len(result) > 3 && !bytes.Contains(result, []byte(secret)), "telemetry absent or leaked secret")
		if path == "/v1/logs" {
			require(bytes.Contains(result, []byte("[REDACTED]")), "secret log not redacted")
		}
	}
	if os.Getenv("ROOKLET_PHASE07") == "1" {
		remoteDemo(ctx, packageDir, groups, state, cert, keyFile, controlAddr, invoke, secret, client, log, stopControl, func() {
			stopControl = start(ctx, binary("controlplane"), args, env, log, false)
			waitTCP(ctx, controlAddr)
		})
	}
	if os.Getenv("ROOKLET_PHASE09") == "1" {
		modelDemo(&api, packageDir, management)
		if os.Getenv("ROOKLET_PHASE10") == "1" {
			policyDemo(&api, management)
		}
	}
	if os.Getenv("ROOKLET_PHASE11") == "1" {
		regionalDemo(&api, regional, packageDir, state, management, log)
	}
	if os.Getenv("ROOKLET_PHASE12") == "1" {
		customerDemo(&api, owner, data, digest)
	}
	rotated := api.call("POST", "/v1/tokens/rotate", owner, map[string]any{"Token": management, "Seconds": 300}, 200)
	var issued struct{ Token string }
	must(json.Unmarshal(rotated, &issued))
	require(issued.Token != "", "rotation missing token")
	api.call("GET", "/v1/logs", management, nil, 404)
	api.call("GET", "/v1/logs", issued.Token, nil, 200)
	api.call("POST", "/v1/tokens/revoke", owner, map[string]string{"Token": invoke}, 200)
	api.call("POST", "/v1/invoke/endpoint", invoke, abi.Request{Method: "GET", EscapedPath: "/env"}, 404)
	fmt.Println("PASS logs/metrics/audit, token rotation and immediate invocation revocation")
	api.call("DELETE", "/v1/tenant", owner, nil, 200)
	api.call("GET", "/v1/endpoints", issued.Token, nil, 404)
	var count int
	must(db.QueryRow("SELECT count(*) FROM versions WHERE tenant='demo-a'").Scan(&count))
	require(count == 0, "deletion retained secret versions")
	objects, e := blob.NewClient("http://"+objectAddr, blobToken)
	must(e)
	_, e = objects.Get(ctx, "demo-a/project/code/"+digest)
	require(errors.Is(e, blob.ErrMissing), "deletion retained artifact bytes")
	fmt.Println("PASS tenant deletion revokes access and removes secret metadata/artifact bytes")
	fmt.Println("LOCAL MOCK WORKFLOW PASS: all assertions passed; wrapper will verify resource cleanup")
	return nil
}

type demoAPI struct {
	ctx         context.Context
	client      *http.Client
	url, tenant string
	groups      string
	sequence    int
}

func (a *demoAPI) call(method, path, token string, input any, status int) []byte {
	var body []byte
	var err error
	if raw, ok := input.([]byte); ok {
		body = raw
	} else if input != nil {
		body, err = json.Marshal(input)
		must(err)
	}
	request, err := http.NewRequestWithContext(a.ctx, method, a.url+path, bytes.NewReader(body))
	must(err)
	a.sequence++
	request.Header.Set("Idempotency-Key", fmt.Sprintf("demo-%d", a.sequence))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Tenant-ID", a.tenant)
	request.Header.Set("X-Project-ID", "project")
	request.Header.Set("Content-Type", "application/json")
	requestStart := time.Now()
	response, err := a.client.Do(request)
	if err != nil {
		elapsed := time.Since(requestStart).Nanoseconds()
		a.fail(fmt.Sprintf("HTTPS request failed: %s %s class=%s round_trip_ns=%d", method, path, demodiag.RequestError(err), elapsed))
	}
	defer response.Body.Close()
	if response.StatusCode != status {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 1024)).Decode(&failure)
		elapsed := time.Since(requestStart).Nanoseconds()
		a.fail(fmt.Sprintf("unexpected status %d for %s %s, expected %d; class=returned_status code=%q round_trip_ns=%d", response.StatusCode, method, path, status, demodiag.ResponseCode(failure.Error), elapsed))
	}
	require(response.Header.Get("X-Rooklet-Mode") == "local-mock", "runtime not labeled local-mock")
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		a.fail("HTTPS response read failed: class=" + demodiag.RequestError(err))
	}
	return data
}
func (a *demoAPI) fail(message string) {
	// Emit classification first, even if the diagnostic reader cannot finish.
	fmt.Fprintln(os.Stderr, message)
	fmt.Fprintln(os.Stderr, "OWNED TASKS BEFORE DEMO TEARDOWN")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "--diagnostics", a.groups)
	command.Stdout = os.Stderr
	command.Stderr = io.Discard
	if command.Run() != nil {
		fmt.Fprintln(os.Stderr, "owned_task_snapshot_unavailable")
	}
	panic(message)
}

func (a *demoAPI) token(credential, purpose, resource string) string {
	data := a.call("POST", "/v1/tokens", credential, map[string]any{"Purpose": purpose, "Resource": resource, "Seconds": 300}, 200)
	var out struct{ Token string }
	must(json.Unmarshal(data, &out))
	require(out.Token != "", "missing issued token")
	return out.Token
}
func freeAddress() string {
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	must(e)
	address := listener.Addr().String()
	must(listener.Close())
	return address
}
func waitTCP(ctx context.Context, address string) {
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) && ctx.Err() == nil {
		connection, e := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if e == nil {
			connection.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	panic("service startup timeout")
}
func start(ctx context.Context, binary string, args, env []string, log *os.File, unprivileged bool) func() {
	command := exec.CommandContext(ctx, binary, args...)
	command.Env = env
	command.Stdout = log
	command.Stderr = log
	if unprivileged {
		command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	}
	must(command.Start())
	done := make(chan struct{})
	go func() { command.Wait(); close(done) }()
	var once sync.Once
	return func() {
		once.Do(func() {
			command.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				command.Process.Kill()
				<-done
			}
		})
	}
}
func certificate(dir string) (string, string, *x509.CertPool) {
	private, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(e)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Rooklet local mock demo"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, e := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	must(e)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	encoded, e := x509.MarshalPKCS8PrivateKey(private)
	must(e)
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	must(os.WriteFile(certPath, cert, 0600))
	must(os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600))
	roots := x509.NewCertPool()
	require(roots.AppendCertsFromPEM(cert), "certificate setup")
	return certPath, keyPath, roots
}
