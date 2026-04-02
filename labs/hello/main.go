// Command hello runs a trusted local fixture. It is not a production executor.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"rooklet.local/rooklet/internal/invocation"
)

const outputLimit = 64 << 10

type result struct {
	InvocationID string          `json:"invocation_id"`
	Output       string          `json:"output,omitempty"`
	Code         invocation.Code `json:"code,omitempty"`
}

type boundedOutput struct{ bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > outputLimit-b.Len() {
		return 0, errors.New("fixture output limit")
	}
	return b.Buffer.Write(p)
}

func run(ctx context.Context, path string) result {
	id, err := invocation.NewID()
	res := result{InvocationID: id}
	fail := func(code invocation.Code) result { res.Code = code; return res }
	if err != nil {
		return fail(invocation.PlatformError)
	}
	f, err := os.Open(path)
	if err != nil {
		return fail(invocation.InvalidArtifact)
	}
	blob, err := io.ReadAll(io.LimitReader(f, (10<<20)+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil || len(blob) > 10<<20 {
		return fail(invocation.InvalidArtifact)
	}
	config := wazero.NewRuntimeConfigCompiler().WithMemoryLimitPages(2048).WithCloseOnContextDone(true)
	engine := wazero.NewRuntimeWithConfig(ctx, config)
	defer engine.Close(context.Background())
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, engine); err != nil {
		return fail(invocation.PlatformError)
	}
	compiled, err := engine.CompileModule(ctx, blob)
	if err != nil {
		if ctx.Err() != nil {
			return fail(invocation.Timeout)
		}
		return fail(invocation.InvalidArtifact)
	}
	var stdout, stderr boundedOutput
	// Default configuration has no inherited environment or filesystem preopens.
	_, err = engine.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStdout(&stdout).WithStderr(&stderr))
	if err != nil {
		if ctx.Err() != nil {
			return fail(invocation.Timeout)
		}
		return fail(invocation.GuestTrap)
	}
	res.Output = stdout.String()
	return res
}

func main() {
	path := flag.String("wasm", "artifacts/hello.wasm", "trusted hello fixture path")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res := run(ctx, *path)
	if err := json.NewEncoder(os.Stdout).Encode(res); err != nil {
		os.Exit(1)
	}
	if res.Code != "" {
		os.Exit(1)
	}
}
