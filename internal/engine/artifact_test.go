package engine

import (
	"context"
	"os"
	"path/filepath"
	"rooklet.local/rooklet/internal/invocation"
	"testing"
)

func TestReadArtifactBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wasm")
	if err := os.WriteFile(path, make([]byte, 33), 0600); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		_, err := ReadArtifact(context.Background(), path, 32)
		assertCode(t, err, invocation.InvalidArtifact)
	}
	for _, p := range []string{dir, filepath.Join(dir, "missing")} {
		_, err := ReadArtifact(context.Background(), p, 100)
		assertCode(t, err, invocation.InvalidArtifact)
	}
	a, err := ReadArtifact(context.Background(), "testdata/behavior.wasm", 10<<20)
	if err != nil || a.Digest() != artifact(t, "testdata/behavior.wasm").Digest() {
		t.Fatal(a, err)
	}
}
