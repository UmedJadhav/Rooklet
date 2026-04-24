// Executor is a trusted, tenant-owned helper. It processes one bounded frame at
// a time; every frame gets a new Wasm module. It has no storage/network authority.
package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/executor"
	"rooklet.local/rooklet/internal/invocation"
	"rooklet.local/rooklet/internal/sandbox"
	"runtime"
	"time"
)

func main() {
	if os.Geteuid() == 0 {
		os.Exit(2)
	}
	if e := sandbox.Harden(); e != nil {
		os.Exit(2)
	}
	c := engine.DefaultConfig()
	c.MaxConcurrent = 1
	c.CacheEntries = 2
	c.CacheArtifactBytes = 16 << 20
	c.MemoryPages = 1024
	c.CompileTimeout = executor.PreparationLimit
	c.InvokeTimeout = executor.GuestLimit
	runtime, e := engine.New(c)
	if e != nil {
		os.Exit(2)
	}
	defer runtime.Close(context.Background())
	for {
		var in executor.Request
		var frameRead executor.FrameTiming
		if executor.ReadFrameTimed(os.Stdin, &in, &frameRead) != nil {
			return
		}
		out := executor.Response{PID: os.Getpid(), DecodeNanos: frameRead.DecodeNanos, FrameRead: frameRead}
		out = execute(runtime, c, in, out)

		// Raw host diagnostics never escape. Guest stderr is bounded and redacted
		// against every injected environment value before crossing the pipe.
		if executor.WriteFrame(os.Stdout, out) != nil {
			return
		}
	}
}

// execute registers verified bytes in the engine's existing cache or leases a
// reference. Every successful lease creates a fresh guest, even on cache hits.
func execute(machine *engine.Engine, c engine.Config, in executor.Request, out executor.Response) executor.Response {
	start := time.Now()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	if !executor.ValidArtifactDigest(in.ArtifactDigest) || (len(in.Wasm) > 0 && !in.Prefetch) {
		out.Error = "artifact_invalid"
		return out
	}
	rawDigest, err := hex.DecodeString(in.ArtifactDigest)
	if err != nil || len(rawDigest) != 32 || hex.EncodeToString(rawDigest) != in.ArtifactDigest {
		out.Error = "artifact_invalid"
		return out
	}
	var digest [32]byte
	copy(digest[:], rawDigest)
	var program *engine.Program
	if len(in.Wasm) == 0 {
		program, out.CacheHit, err = machine.CachedProgram(context.Background(), digest, engine.FunctionV1)
		if err == nil && program == nil {
			out.ArtifactMissing = true
		}
	} else {
		var artifact engine.Artifact
		artifact, err = engine.NewArtifact(in.Wasm, c.MaxArtifactBytes)
		if err == nil && artifact.Digest() != in.ArtifactDigest {
			out.Error = "artifact_invalid"
			return out
		}
		out.ArtifactNanos = int64(time.Since(start))
		if err == nil {
			var timing engine.Timings
			program, timing, err = machine.Compile(context.Background(), artifact, engine.FunctionV1)
			out.CacheHit, out.CompileNanos = timing.CacheHit, int64(timing.Compile)
		}
	}
	if program != nil && in.Prefetch {
		program.Close()
		out.CacheBytes = machine.Stats().ArtifactBytes
		return out
	}
	if program != nil {
		executeStart := time.Now()
		result, invokeErr := program.InvokeEnvironment(context.Background(), in.Request, in.Environment)
		out.ExecuteNanos = int64(time.Since(executeStart))
		err = invokeErr
		out.Response, out.Logs = result.Response, redact(result.Stderr, in.Environment)
		out.InstantiateNanos = int64(result.Timings.Instantiate)
		out.GuestExecuteNanos = int64(result.Timings.Execute)
		out.GuestMemoryBytes = result.Timings.GuestMemoryBytes
		program.Close()
	}
	if err != nil {
		out.Error = string(invocation.ErrorCode(err))
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	out.AllocationBytes = after.TotalAlloc - before.TotalAlloc
	out.CacheBytes = machine.Stats().ArtifactBytes
	return out
}

func redact(log []byte, env map[string]string) []byte {
	out := make([]byte, 0, min(len(log), 64<<10))
	for len(log) > 0 && len(out) < 64<<10 {
		matched := 0
		for _, value := range env {
			if len(value) > matched && bytes.HasPrefix(log, []byte(value)) {
				matched = len(value)
			}
		}
		if matched > 0 {
			replacement := []byte("[REDACTED]")
			remaining := (64 << 10) - len(out)
			out = append(out, replacement[:min(len(replacement), remaining)]...)
			log = log[matched:]
		} else {
			out = append(out, log[0])
			log = log[1:]
		}
	}
	return out
}
