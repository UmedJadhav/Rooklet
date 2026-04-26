// A real management HTTP journey; run against cmd/controlplane with its isolated
// Linux validator and independently running cmd/blobstore.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/control"
	"strings"
	"sync"
	"syscall"
	"time"
)

type client struct {
	url, token string
	http       *http.Client
}

func (c client) call(method, path, key string, input, out any, want int) error {
	var body io.Reader
	switch v := input.(type) {
	case []byte:
		body = bytes.NewReader(v)
	case nil:
	default:
		b, e := json.Marshal(v)
		if e != nil {
			return e
		}
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequest(method, c.url+path, body)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Idempotency-Key", key)
	res, e := c.http.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if e != nil {
		return e
	}
	if res.StatusCode != want {
		return fmt.Errorf("%s %s: status=%d expected=%d body=%s", method, path, res.StatusCode, want, data)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
func main() {
	url := flag.String("url", "http://127.0.0.1:8090", "control address")
	wasm := flag.String("wasm", "artifacts/function.wasm", "source-built fixture")
	routes := flag.String("routes", "", "optional consumer db for convergence check")
	stopPID := flag.Int("shutdown-pid", 0, "optional own demo controller PID for active shutdown drill")
	cgroup := flag.String("cgroup", "", "own demo validator cgroup root")
	flag.Parse()
	if err := run(*url, *wasm, *routes, *stopPID, *cgroup); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(url, wasm, routePath string, stopPID int, cgroup string) error {
	c := client{url, os.Getenv("ROOKLET_CONTROL_TOKEN"), &http.Client{Timeout: 40 * time.Second}}
	for start := time.Now(); ; {
		if e := c.call("GET", "/v1/endpoints", "", nil, nil, 200); e == nil {
			break
		}
		if time.Since(start) > 10*time.Second {
			return fmt.Errorf("control startup timeout")
		}
		time.Sleep(50 * time.Millisecond)
	}
	data, err := os.ReadFile(wasm)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("run%d", time.Now().UnixNano())
	endpoint := id + "endpoint"
	code := id + "code"
	config := id + "config"
	model := id + "model"
	secret := id + "secret"
	r1 := id + "r1"
	r2 := id + "r2"
	ctxpath := "/v1/endpoints/" + endpoint
	must := func(e error) {
		if e != nil {
			panic(e)
		}
	}
	// Panic recovery in this lab turns assertion failure into an explicit process failure.
	must(c.call("POST", "/v1/endpoints", "endpoint-"+id, map[string]string{"ID": endpoint}, nil, 200))
	must(c.call("POST", "/v1/versions", "config-"+id, map[string]string{"ID": config, "Kind": "config", "Value": "{}"}, nil, 200))
	must(c.call("POST", "/v1/versions", "secret-"+id, map[string]string{"ID": secret, "Kind": "secret", "Value": "version-reference-only"}, nil, 200))
	upload := func(name, kind string, b []byte, finalStatus int) {
		in := map[string]any{"ID": name, "Kind": kind, "Size": len(b), "Digest": fmt.Sprintf("%x", sha256.Sum256(b))}
		must(c.call("POST", "/v1/artifacts", name, in, nil, 200))
		must(c.call("POST", "/v1/artifacts", name, in, nil, 200))
		must(c.call("PUT", "/v1/artifacts/"+name+"/bytes", "", b, nil, 200))
		must(c.call("POST", "/v1/artifacts/"+name+"/finalize", "", nil, nil, finalStatus))
	}
	started := time.Now()
	upload(code, "code", data, 200)
	upload(model, "model", []byte("versioned-model"), 200)
	upload(id+"invalid", "code", []byte("not wasm"), 422)
	upload(id+"policy", "code", []byte{0, 97, 115, 109, 1, 0, 0, 0}, 422)
	invalid := control.Release{ID: id + "badrelease", Endpoint: endpoint, Artifact: id + "invalid", Config: config, ABI: "function-abi-v1"}
	must(c.call("POST", "/v1/releases", invalid.ID, invalid, nil, 409))
	var bound control.Release
	for _, r := range []string{r1, r2} {
		in := control.Release{ID: r, Endpoint: endpoint, Artifact: code, Config: config, Model: model, Secrets: []string{secret}, ABI: "function-abi-v1"}
		must(c.call("POST", "/v1/releases", r, in, &bound, 200))
	}
	if bound.Digest != fmt.Sprintf("%x", sha256.Sum256(data)) || bound.ModelDigest == "" {
		return fmt.Errorf("immutable bindings missing")
	}
	var before, after control.Endpoint
	must(c.call("GET", ctxpath, "", nil, &before, 200))
	var preview abi.Response
	must(c.call("POST", "/v1/releases/"+r1+"/preview", "", abi.Request{Method: "POST", EscapedPath: "/echo", Body: []byte("durable-preview")}, &preview, 200))
	if preview.Status != 201 || string(preview.Body) != "durable-preview" {
		return fmt.Errorf("wrong preview: %+v", preview)
	}
	must(c.call("GET", ctxpath, "", nil, &after, 200))
	if before != after {
		return fmt.Errorf("preview changed route")
	}
	// Both requests target the same generation. Only one may win.
	var wg sync.WaitGroup
	results := make(chan int, 2)
	errs := make(chan error, 2)
	for _, release := range []string{r1, r2} {
		wg.Add(1)
		go func(release string) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{"Release": release, "Expected": 0})
			req, _ := http.NewRequest("PUT", c.url+ctxpath+"/active", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+c.token)
			req.Header.Set("Idempotency-Key", "race-"+release)
			res, e := c.http.Do(req)
			if e != nil {
				errs <- e
				return
			}
			defer res.Body.Close()
			io.Copy(io.Discard, res.Body)
			results <- res.StatusCode
		}(release)
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		return e
	}
	counts := map[int]int{}
	for status := range results {
		counts[status]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		return fmt.Errorf("CAS race: %v", counts)
	}
	must(c.call("GET", ctxpath, "", nil, &after, 200))
	first := after.Active
	other := r1
	if first == r1 {
		other = r2
	}
	must(c.call("PUT", ctxpath+"/active", "second-"+id, map[string]any{"Release": other, "Expected": 1}, nil, 200))
	rollback := map[string]any{"Release": first, "Expected": 2, "Rollback": true}
	must(c.call("PUT", ctxpath+"/active", "rollback-"+id, rollback, nil, 200))
	must(c.call("PUT", ctxpath+"/active", "rollback-"+id, rollback, nil, 200))
	must(c.call("GET", ctxpath, "", nil, &after, 200))
	if after.Generation != 3 || after.Active != first {
		return fmt.Errorf("rollback mismatch: %+v", after)
	}
	if routePath != "" {
		routes, e := control.OpenRoutes(routePath)
		if e != nil {
			return e
		}
		defer routes.Close()
		for start := time.Now(); ; {
			event, e := routes.Get(context.Background(), control.Scope{Tenant: "dev", Project: "dev"}, endpoint)
			if e == nil && event.Generation == 3 {
				break
			}
			if time.Since(start) > 5*time.Second {
				return fmt.Errorf("outbox did not converge")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if stopPID > 0 {
		if err := activeShutdown(c, r1, stopPID, cgroup); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"artifact_sha256": bound.Digest, "artifact_bytes": len(data), "actual_isolated_validation": true, "invalid_and_policy_rejected": true, "preview_status": preview.Status, "preview_preserved_generation": true, "publish_successes": counts[200], "publish_conflicts": counts[409], "rollback_generation": after.Generation, "elapsed_ms": time.Since(started).Milliseconds()})
}

func activeShutdown(c client, release string, pid int, cgroup string) error {
	done := make(chan error, 1)
	go func() {
		done <- c.call("POST", "/v1/releases/"+release+"/preview", "", abi.Request{Method: "GET", EscapedPath: "/sleep"}, nil, 200)
	}()
	start := time.Now()
	for {
		entries, err := os.ReadDir(cgroup)
		if err != nil {
			return err
		}
		active := false
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), "validation-") {
				events, e := os.ReadFile(filepath.Join(cgroup, entry.Name(), "cgroup.events"))
				if e == nil && strings.Contains(string(events), "populated 1") {
					active = true
				}
			}
		}
		if active {
			break
		}
		select {
		case e := <-done:
			return fmt.Errorf("preview finished before shutdown: %v", e)
		default:
		}
		if time.Since(start) > 5*time.Second {
			return fmt.Errorf("no active validator before shutdown")
		}
		time.Sleep(5 * time.Millisecond)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	start = time.Now()
	if err = process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case err := <-done:
		if err == nil {
			return fmt.Errorf("shutdown preview unexpectedly succeeded")
		}
	case <-time.After(5 * time.Second):
		return fmt.Errorf("preview did not terminate")
	}
	for {
		entries, err := os.ReadDir(cgroup)
		if err != nil {
			return err
		}
		remaining := 0
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), "validation-") {
				remaining++
			}
		}
		if remaining == 0 {
			break
		}
		if time.Since(start) > 5*time.Second {
			return fmt.Errorf("validator scopes survived shutdown")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"active_preview_sigterm": true, "scope_count_after_shutdown": 0, "shutdown_elapsed_ms": time.Since(start).Milliseconds()})
}
