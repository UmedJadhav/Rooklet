// Package command implements the small, executable phase-zero tool surface.
package command

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"

	"rooklet.local/rooklet/internal/invocation"
)

const maxArtifactBytes = 10 << 20

// Run returns a process exit status. The service entrypoints expose diagnostics
// until their phases implement service lifecycles; none claims to be ready.
func Run(role string, args []string, out, stderr io.Writer) int {
	if role == "rooklet" && len(args) > 0 && args[0] == "api" {
		return api(args[1:], out, stderr)
	}
	if len(args) == 1 && args[0] == "doctor" {
		report := struct{ Role, Go, OS, Arch, Status string }{role, runtime.Version(), runtime.GOOS, runtime.GOARCH, "development-only; service not implemented"}
		if err := json.NewEncoder(out).Encode(report); err != nil {
			fmt.Fprintln(stderr, "write diagnostic:", err)
			return 1
		}
		return 0
	}
	if role == "rooklet" && len(args) == 2 && args[0] == "inspect" {
		return inspect(args[1], out, stderr)
	}
	fmt.Fprintf(stderr, "usage: %s doctor\n", role)
	if role == "rooklet" {
		fmt.Fprintln(stderr, "       rooklet inspect <wasm-file> (header and digest only)")
	}
	return 2
}

func inspect(path string, out, stderr io.Writer) int {
	id, err := invocation.NewID()
	if err != nil {
		fmt.Fprintln(stderr, invocation.PlatformError)
		return 1
	}
	fail := func(code invocation.Code) int { fmt.Fprintf(stderr, "invocation_id=%s code=%s\n", id, code); return 1 }
	f, err := os.Open(path)
	if err != nil {
		return fail(invocation.InvalidArtifact)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxArtifactBytes+1))
	if err != nil || len(b) > maxArtifactBytes || len(b) < 8 || string(b[:8]) != "\x00asm\x01\x00\x00\x00" {
		return fail(invocation.InvalidArtifact)
	}
	digest := sha256.Sum256(b)
	report := struct {
		InvocationID string `json:"invocation_id"`
		SHA256       string `json:"sha256"`
		Bytes        int    `json:"bytes"`
		Validation   string `json:"validation"`
	}{id, hex.EncodeToString(digest[:]), len(b), "header only; not engine or ABI validation"}
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return fail(invocation.PlatformError)
	}
	return 0
}
