//go:build linux

package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"testing"
	"time"
)

var retained [][]byte

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "validate" {
		data, _ := io.ReadAll(os.Stdin)
		switch string(data) {
		case "loop":
			for {
			}
		case "memory":
			for {
				b := make([]byte, 1<<20)
				for i := range b {
					b[i] = 1
				}
				retained = append(retained, b)
			}
		default:
			os.Exit(2)
		}
	}
	os.Exit(m.Run())
}
func TestLinuxHardBudgetsAndRecovery(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	binary := os.Getenv("ROOKLET_TEST_VALIDATOR")
	fixture := os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" || fixture == "" {
		t.Skip("requires delegated Linux cgroup and built validator/fixture")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for trial := 0; trial < 5; trial++ {
		for _, mode := range []string{"loop", "memory"} {
			p, err := New(self, root, 128<<20, 750*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			err = p.Validate(context.Background(), []byte(mode))
			if !errors.Is(err, ErrBudget) {
				t.Fatalf("%s: %v", mode, err)
			}
			var terminated *Termination
			if !errors.As(err, &terminated) {
				t.Fatal(err)
			}
			if mode == "loop" && terminated.Cause != "deadline" {
				t.Fatal(terminated)
			}
			if mode == "memory" && (terminated.Cause != "memory" || terminated.OOMKills < 1 || terminated.MemoryPeak <= 0) {
				t.Fatal(terminated)
			}
			t.Logf("trial=%d mode=%s elapsed=%s result=%v", trial, mode, time.Since(start), err)
		}
		// Real compiler work is also denied by a deliberately inadequate native cap.
		low, _ := New(binary, root, 16<<20, 10*time.Second)
		if err = low.Validate(context.Background(), data); !errors.Is(err, ErrBudget) {
			t.Fatalf("compiler memory: %v", err)
		}
		var oom *Termination
		if !errors.As(err, &oom) || oom.Cause != "memory" || oom.OOMKills < 1 {
			t.Fatalf("compiler did not OOM: %v", err)
		}
		t.Logf("trial=%d real_compiler=%v", trial, oom)
		good, _ := New(binary, root, 512<<20, 20*time.Second)
		start := time.Now()
		if err = good.Validate(context.Background(), data); err != nil {
			t.Fatalf("healthy after kill: %v", err)
		}
		t.Logf("trial=%d healthy_compile=%s", trial, time.Since(start))
		if err = good.Validate(context.Background(), []byte("not wasm")); !errors.Is(err, ErrRejected) {
			t.Fatal(err)
		}
		scopes, err := filepath.Glob(filepath.Join(root, "validation-*"))
		if err != nil || len(scopes) != 0 {
			t.Fatalf("scopes=%v err=%v", scopes, err)
		}
	}
}

func TestRecoverAbandonedScope(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	if root == "" {
		t.Skip("requires delegated Linux cgroup")
	}
	group, err := os.MkdirTemp(root, "validation-")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := New("/unused", root, 32<<20, time.Second)
	if err = p.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(group); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestCleanupFailureQuarantinesAdmission(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	binary := os.Getenv("ROOKLET_TEST_VALIDATOR")
	fixture := os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" || fixture == "" {
		t.Skip("requires delegated Linux cgroup")
	}
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	p, _ := New(self, root, 128<<20, 500*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- p.Validate(context.Background(), []byte("loop")) }()
	var scope string
	for start := time.Now(); ; {
		groups, _ := filepath.Glob(filepath.Join(root, "validation-*"))
		if len(groups) == 1 {
			scope = groups[0]
			break
		}
		if time.Since(start) > time.Second {
			t.Fatal("scope never created")
		}
		time.Sleep(time.Millisecond)
	}
	nested := filepath.Join(scope, "block-removal")
	if e = os.Mkdir(nested, 0700); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	if e = p.Validate(context.Background(), []byte("loop")); !errors.Is(e, ErrUnavailable) {
		t.Fatal("poisoned runner admitted", e)
	}
	groups, _ := filepath.Glob(filepath.Join(root, "validation-*"))
	if len(groups) != 1 {
		t.Fatal(groups)
	}
	if e = os.Remove(nested); e != nil {
		t.Fatal(e)
	}
	if e = p.Recover(context.Background()); e != nil {
		t.Fatal(e)
	}
	p.Binary = binary
	p.Timeout = 20 * time.Second
	p.MemoryBytes = 512 << 20
	data, e := os.ReadFile(fixture)
	if e != nil {
		t.Fatal(e)
	}
	if e = p.Validate(context.Background(), data); e != nil {
		t.Fatal(e)
	}
	if e = p.Close(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e = p.Validate(context.Background(), data); !errors.Is(e, ErrUnavailable) {
		t.Fatal("closed runner admitted", e)
	}
}

func TestMaximumArtifactPreviewEnvelope(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	binary := os.Getenv("ROOKLET_TEST_VALIDATOR")
	fixture := os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" || fixture == "" {
		t.Skip("requires Linux fixture")
	}
	data, e := os.ReadFile(fixture)
	if e != nil {
		t.Fatal(e)
	}
	remaining := (10 << 20) - len(data)
	var encoded []byte
	bodySize := remaining - 5
	for {
		encoded = nil
		n := uint32(bodySize)
		for {
			b := byte(n & 127)
			n >>= 7
			if n != 0 {
				b |= 128
			}
			encoded = append(encoded, b)
			if n == 0 {
				break
			}
		}
		next := remaining - 1 - len(encoded)
		if next == bodySize {
			break
		}
		bodySize = next
	}
	data = append(data, 0)
	data = append(data, encoded...)
	data = append(data, make([]byte, bodySize)...)
	if len(data) != 10<<20 {
		t.Fatal(len(data))
	}
	request := abi.Request{Method: "POST", EscapedPath: "/echo", Body: bytes.Repeat([]byte("x"), abi.MaxBodyBytes)}
	payload, e := json.Marshal(struct {
		Wasm    []byte
		Request abi.Request
	}{data, request})
	if e != nil {
		t.Fatal(e)
	}
	p, _ := New(binary, root, 512<<20, 20*time.Second)
	result, e := p.Run(context.Background(), "preview", payload)
	if e != nil {
		t.Fatal(e)
	}
	var response abi.Response
	if e = json.Unmarshal(result, &response); e != nil || response.Status != 201 || !bytes.Equal(response.Body, request.Body) {
		t.Fatal(response.Status, len(response.Body), e)
	}
	t.Logf("artifact_bytes=%d encoded_preview_bytes=%d response_body_bytes=%d", len(data), len(payload), len(response.Body))
}
