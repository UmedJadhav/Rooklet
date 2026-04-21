package command

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	for _, role := range []string{"rooklet", "gateway", "worker", "controlplane"} {
		var out, err bytes.Buffer
		if Run(role, []string{"doctor"}, &out, &err) != 0 || !json.Valid(out.Bytes()) {
			t.Fatalf("doctor %s: %s", role, err.String())
		}
		if Run(role, []string{"serve"}, &out, &err) != 2 {
			t.Fatal("unimplemented service reported success")
		}
	}
}

func TestInspect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.wasm")
	for _, tc := range []struct {
		name    string
		content []byte
		want    int
	}{
		{"header", []byte("\x00asm\x01\x00\x00\x00"), 0},
		{"truncated", []byte("\x00asm"), 1},
		{"wrong-version", []byte("\x00asm\x02\x00\x00\x00"), 1},
		{"oversize", make([]byte, maxArtifactBytes+1), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, tc.content, 0600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			if got := Run("rooklet", []string{"inspect", path}, &out, &stderr); got != tc.want {
				t.Fatalf("exit %d: %s", got, stderr.String())
			}
			if tc.want != 0 && (strings.Contains(stderr.String(), path) || !strings.Contains(stderr.String(), "invocation_id=")) {
				t.Fatalf("unsafe failure: %s", stderr.String())
			}
		})
	}
}
