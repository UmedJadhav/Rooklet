// Command engine measures a local engine lifecycle. It is not a load generator
// or a security-isolated executor. Every JSON line is directly observed evidence.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/invocation"
)

type sample struct {
	Kind        string         `json:"kind"`
	Mode        engine.Mode    `json:"mode"`
	Guest       string         `json:"guest"`
	Trial       int            `json:"trial"`
	State       string         `json:"cache_state"`
	Read        time.Duration  `json:"read_ns"`
	Prepare     time.Duration  `json:"prepare_ns"`
	Instantiate time.Duration  `json:"instantiate_ns"`
	Execute     time.Duration  `json:"execute_ns"`
	Decode      time.Duration  `json:"decode_ns"`
	Total       time.Duration  `json:"total_ns"`
	Timing      engine.Timings `json:"engine_timing"`
}
type resources struct {
	Kind      string
	Mode      engine.Mode
	Calls     int
	RSSKiB    int64
	FDs       int
	HeapAlloc uint64
	Stats     engine.Stats
}

func emit(v any) error { return json.NewEncoder(os.Stdout).Encode(v) }
func measureResources(e *engine.Engine, mode engine.Mode, calls int, kind string) error {
	runtime.GC()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	rss := int64(-1)
	if out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output(); err == nil {
		if value, parseErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); parseErr == nil {
			rss = value
		}
	}
	dir := "/dev/fd"
	if runtime.GOOS == "linux" {
		dir = "/proc/self/fd"
	}
	fds := -1
	if entries, err := os.ReadDir(dir); err == nil {
		fds = len(entries)
	}
	return emit(resources{kind, mode, calls, rss, fds, mem.HeapAlloc, e.Stats()})
}
func decode(r engine.Result, guest string) error {
	if guest == "pure" {
		if len(r.Values) != 1 || r.Values[0] != 42 {
			return errors.New("bad add result")
		}
		return nil
	}
	var out struct {
		Input       string
		Calls       int
		Environment []string
		FileDenied  bool
	}
	if err := json.Unmarshal(r.Stdout, &out); err != nil {
		return err
	}
	if out.Input != "measurement" || out.Calls != 1 || len(out.Environment) != 0 || !out.FileDenied {
		return errors.New("WASI state/capability mismatch")
	}
	return nil
}
func invoke(p *engine.Program, guest string) (engine.Result, error) {
	if guest == "pure" {
		return p.Call(context.Background(), "add", 40, 2)
	}
	return p.Run(context.Background(), []byte("measurement"))
}
func pairedTrial(mode engine.Mode, guest, path string, trial int) (resultErr error) {
	cfg := engine.DefaultConfig()
	cfg.Mode = mode
	e, err := engine.New(cfg)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, e.Close(context.Background())) }()
	for _, state := range []string{"miss", "hit"} {
		row := sample{Kind: "timing", Mode: mode, Guest: guest, Trial: trial, State: state}
		total := time.Now()
		start := time.Now()
		a, err := engine.ReadArtifact(context.Background(), path, cfg.MaxArtifactBytes)
		row.Read = time.Since(start)
		if err != nil {
			return err
		}
		profile := engine.Pure
		if guest == "command" {
			profile = engine.WASICommand
		}
		start = time.Now()
		p, timing, err := e.Compile(context.Background(), a, profile)
		row.Prepare = time.Since(start)
		row.Timing = timing
		if err != nil {
			return err
		}
		r, callErr := invoke(p, guest)
		row.Instantiate = r.Timings.Instantiate
		row.Execute = r.Timings.Execute
		start = time.Now()
		decodeErr := decode(r, guest)
		row.Decode = time.Since(start)
		closeErr := p.Close()
		row.Total = time.Since(total)
		if err := errors.Join(callErr, decodeErr, closeErr); err != nil {
			return err
		}
		if timing.CacheHit != (state == "hit") {
			return errors.New("cache state mismatch")
		}
		if err := emit(row); err != nil {
			return err
		}
	}
	return nil
}
func trials(mode engine.Mode, guest, path string, n int) error {
	for trial := 1; trial <= n; trial++ {
		if err := pairedTrial(mode, guest, path, trial); err != nil {
			return err
		}
	}
	return nil
}
func soak(mode engine.Mode, n int) error {
	cfg := engine.DefaultConfig()
	cfg.Mode = mode
	e, err := engine.New(cfg)
	if err != nil {
		return err
	}
	defer e.Close(context.Background())
	a, err := engine.ReadArtifact(context.Background(), "internal/engine/testdata/behavior.wasm", cfg.MaxArtifactBytes)
	if err != nil {
		return err
	}
	if err := measureResources(e, mode, 0, "soak-before"); err != nil {
		return err
	}
	for i := 1; i <= n; i++ {
		p, _, err := e.Compile(context.Background(), a, engine.Pure)
		if err != nil {
			return err
		}
		fn := "state"
		if i%10 == 0 {
			fn = "trap"
		}
		r, callErr := p.Call(context.Background(), fn)
		closeErr := p.Close()
		if closeErr != nil {
			return closeErr
		}
		if fn == "trap" {
			if invocation.ErrorCode(callErr) != invocation.GuestTrap {
				return fmt.Errorf("trap: %v", callErr)
			}
		} else if callErr != nil || r.Values[0] != 2 {
			return fmt.Errorf("state leak: %v", callErr)
		}
		if i%(max(1, n/5)) == 0 {
			if err := measureResources(e, mode, i, "soak-sample"); err != nil {
				return err
			}
		}
	}
	// Repeated invalid modules and start failures check cleanup paths as well.
	for range 50 {
		invalid, _ := engine.NewArtifact([]byte("invalid!"), 8)
		_, _, err := e.Compile(context.Background(), invalid, engine.Pure)
		if invocation.ErrorCode(err) != invocation.InvalidArtifact {
			return fmt.Errorf("invalid: %v", err)
		}
		for _, name := range []string{"start-trap", "start-loop"} {
			bad, err := engine.ReadArtifact(context.Background(), "internal/engine/testdata/"+name+".wasm", cfg.MaxArtifactBytes)
			if err != nil {
				return err
			}
			p, _, err := e.Compile(context.Background(), bad, engine.Pure)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
			_, err = p.Call(ctx, "run")
			cancel()
			_ = p.Close()
			want := invocation.GuestTrap
			if name == "start-loop" {
				want = invocation.Timeout
			}
			if invocation.ErrorCode(err) != want {
				return fmt.Errorf("%s: %v", name, err)
			}
		}
	}
	if err := measureResources(e, mode, n, "after-failures"); err != nil {
		return err
	}
	if err := e.Close(context.Background()); err != nil {
		return err
	}
	return measureResources(e, mode, n, "after-close")
}
func commandSoak(mode engine.Mode, n int) (resultErr error) {
	cfg := engine.DefaultConfig()
	cfg.Mode = mode
	e, err := engine.New(cfg)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, e.Close(context.Background())) }()
	a, err := engine.ReadArtifact(context.Background(), "artifacts/engine.wasm", cfg.MaxArtifactBytes)
	if err != nil {
		return err
	}
	if err := measureResources(e, mode, 0, "command-before"); err != nil {
		return err
	}
	for i := 1; i <= n; i++ {
		p, _, err := e.Compile(context.Background(), a, engine.WASICommand)
		if err != nil {
			return err
		}
		input := "measurement"
		switch i % 10 {
		case 0:
			input = "trap"
		case 1:
			input = "stdout-flood"
		case 2:
			input = "stderr-flood"
		case 3:
			input = "loop"
		case 4:
			input = "sleep"
		}
		ctx := context.Background()
		cancel := func() {}
		if input == "loop" || input == "sleep" {
			ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
		}
		r, callErr := p.Run(ctx, []byte(input))
		cancel()
		closeErr := p.Close()
		if closeErr != nil {
			return closeErr
		}
		switch input {
		case "measurement":
			if err := errors.Join(callErr, decode(r, "command")); err != nil {
				return err
			}
		default:
			want := invocation.GuestTrap
			if strings.HasSuffix(input, "flood") {
				want = invocation.QuotaRejected
			}
			if input == "loop" || input == "sleep" {
				want = invocation.Timeout
			}
			if invocation.ErrorCode(callErr) != want {
				return fmt.Errorf("%s: %v", input, callErr)
			}
		}
		if i%max(1, n/5) == 0 {
			if err := measureResources(e, mode, i, "command-sample"); err != nil {
				return err
			}
		}
	}
	if err := e.Close(context.Background()); err != nil {
		return err
	}
	return measureResources(e, mode, n, "command-after-close")
}
func run() error {
	count := flag.Int("trials", 5, "paired miss/hit trials per guest/mode")
	commandCount := flag.Int("command-soak", 100, "repeated WASI calls per mode (half deliberate failures)")
	soakCount := flag.Int("soak", 1000, "pure invocations per mode (10% traps)")
	commit := flag.String("commit", "unrecorded", "exact tested source commit")
	flag.Parse()
	if *count < 1 || *count > 100 || *soakCount < 1 || *soakCount > 100000 || *commandCount < 1 || *commandCount > 10000 {
		return errors.New("invalid experiment size")
	}
	// Empty instrumentation baseline; report all samples, do not subtract it.
	baseline := make([]int64, 100)
	for i := range baseline {
		s := time.Now()
		baseline[i] = time.Since(s).Nanoseconds()
	}
	artifacts := map[string]string{}
	for _, path := range []string{"internal/engine/testdata/behavior.wasm", "artifacts/engine.wasm"} {
		a, err := engine.ReadArtifact(context.Background(), path, 10<<20)
		if err != nil {
			return err
		}
		artifacts[path] = a.Digest()
	}
	if err := emit(struct {
		Kind, Commit, Engine, Go, OS, Arch, StartedUTC string
		CPUs                                           int
		Limits                                         engine.Config
		ArtifactDigests                                map[string]string
		TimerBaselineNS                                []int64
	}{"manifest", *commit, engine.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH, time.Now().UTC().Format(time.RFC3339), runtime.NumCPU(), engine.DefaultConfig(), artifacts, baseline}); err != nil {
		return err
	}
	for _, mode := range []engine.Mode{engine.Interpreter, engine.Compiler} {
		if err := trials(mode, "pure", "internal/engine/testdata/behavior.wasm", *count); err != nil {
			return err
		}
		if err := trials(mode, "command", "artifacts/engine.wasm", *count); err != nil {
			return err
		}
		if err := soak(mode, *soakCount); err != nil {
			return err
		}
		if err := commandSoak(mode, *commandCount); err != nil {
			return err
		}
	}
	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
