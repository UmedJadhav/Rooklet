// A trusted helper executable. Hostile bytes are read only after the parent has
// placed this process into a separately limited cgroup via clone3.
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"time"
)

type previewInput struct {
	Wasm    []byte
	Request abi.Request
}

func main() {
	if len(os.Args) != 2 {
		os.Exit(2)
	}
	if err := harden(); err != nil {
		os.Exit(2)
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 16<<20+1))
	if err != nil || len(data) > 16<<20 {
		os.Exit(1)
	}
	var request abi.Request
	switch os.Args[1] {
	case "validate":
	case "preview":
		var in previewInput
		if err = json.Unmarshal(data, &in); err != nil {
			os.Exit(1)
		}
		data = in.Wasm
		request = in.Request
	default:
		os.Exit(2)
	}
	c := engine.DefaultConfig()
	c.MaxConcurrent = 1
	c.CacheEntries = 1
	c.CompileTimeout = 25 * time.Second
	c.InvokeTimeout = time.Second
	e, err := engine.New(c)
	if err != nil {
		os.Exit(2)
	}
	defer e.Close(context.Background())
	a, err := engine.NewArtifact(data, c.MaxArtifactBytes)
	if err != nil {
		os.Exit(1)
	}
	p, _, err := e.Compile(context.Background(), a, engine.FunctionV1)
	if err != nil {
		os.Exit(1)
	}
	defer p.Close()
	if os.Args[1] == "preview" {
		result, err := p.Invoke(context.Background(), request)
		if err != nil {
			os.Exit(1)
		}
		if err = json.NewEncoder(os.Stdout).Encode(result.Response); err != nil {
			os.Exit(1)
		}
	} else {
		_, _ = os.Stdout.Write([]byte("valid\n"))
	}
}
