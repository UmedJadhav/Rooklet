//go:build linux

package executor

import (
	"context"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"path/filepath"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/invocation"
	"rooklet.local/rooklet/internal/sandbox"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLinuxReuseIsolation(t *testing.T) {
	root, binary, wasm := os.Getenv("ROOKLET_TEST_CGROUP"), os.Getenv("ROOKLET_TEST_EXECUTOR"), os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" || wasm == "" {
		t.Skip("real delegated Linux supervisor prerequisites")
	}
	s, e := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: 256 << 20, MaxSlots: 2, PerTenant: 1, Timeout: 5 * time.Second})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	data, e := os.ReadFile(wasm)
	if e != nil {
		t.Fatal(e)
	}
	in := Request{Wasm: data, Request: abi.Request{Method: "GET", EscapedPath: "/"}}
	a, ma, e := s.Invoke(context.Background(), "a", in)
	if e != nil || a.Error != "" || ma.Exchanges != 3 {
		t.Fatalf("first: %+v %+v %v", a, ma, e)
	}
	b, mb, e := s.Invoke(context.Background(), "a", in)
	if e != nil || b.Error != "" || !b.CacheHit || ma.PID != mb.PID || mb.Exchanges != 2 || mb.FrameWrite.Bytes > 4096 {
		t.Fatalf("reuse: %+v %+v %v", b, mb, e)
	}
	_, mc, e := s.Invoke(context.Background(), "b", in)
	if e != nil || mc.PID == ma.PID || mc.Exchanges != 3 {
		t.Fatal("tenant process reuse", mc, e)
	}
	status, e := os.ReadFile(filepath.Join("/proc", fmt.Sprint(ma.PID), "status"))
	if e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{"NoNewPrivs:\t1", "Seccomp:\t2", "CapEff:\t0000000000000000"} {
		if !strings.Contains(string(status), want) {
			t.Fatalf("missing %s: %s", want, status)
		}
	}
	if e = s.Revoke("a"); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.Invoke(context.Background(), "a", in); e != ErrFailed {
		t.Fatal("revoked tenant readmitted", e)
	}
	_, md, e := s.Invoke(context.Background(), "c", in)
	if e != nil || md.PID == ma.PID || md.Exchanges != 3 {
		t.Fatal("replacement", md, e)
	}
	t.Logf("tenant a pid=%d reused=%d; b pid=%d; replacement tenant c=%d; peak=%d", ma.PID, mb.PID, mc.PID, md.PID, ma.MemoryPeak)
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	entries, e := os.ReadDir(root)
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatal("leaked scope", entry.Name())
		}
	}
}

var nativeMemory [][]byte

func TestMain(m *testing.M) {
	if os.Args[0] == "/executor" && (coldStageHelper == "1" || coldStageHelper == "budget25") {
		coldStageHelperMain()
	}
	if len(os.Args) > 1 && os.Args[1] == "supervisor-crash-helper" {
		binary, e := os.Executable()
		if e != nil {
			os.Exit(10)
		}
		s, e := New(Config{RootBase: os.Getenv("ROOKLET_TEST_EXECUTOR_ROOT"), Binary: binary, CgroupRoot: os.Getenv("ROOKLET_TEST_CGROUP"), MemoryBytes: 64 << 20, MaxSlots: 1, PerTenant: 1, Timeout: time.Second})
		if e != nil {
			os.Exit(11)
		}
		_, m, e := s.Invoke(context.Background(), "orphan", Request{})
		if e != nil {
			os.Exit(12)
		}
		if os.WriteFile(os.Getenv("ROOKLET_TEST_CRASH_READY"), []byte(strconv.Itoa(m.PID)), 0600) != nil {
			os.Exit(13)
		}
		for {
			time.Sleep(time.Hour)
		}
	}

	if os.Args[0] == "/executor" {
		runtime.LockOSThread()
		begin := make(chan struct{})
		hold := make(chan struct{})
		result := make(chan int, 32)
		ready := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			close(ready)
			<-begin
			if !denied() {
				result <- 0
			} else {
				result <- unix.Gettid()
			}
			<-hold
		}()
		<-ready
		before, _ := runtime.ThreadCreateProfile(nil)
		if before > 12 {
			os.Exit(5)
		}
		if sandbox.Harden() != nil {
			os.Exit(3)
		}
		close(begin)
		// More simultaneously pinned post-policy goroutines than all pre-policy
		// Go threads guarantees at least one newly created kernel thread.
		for i := 0; i < before+1; i++ {
			go func() {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				if !denied() {
					result <- 0
				} else {
					result <- unix.Gettid()
				}
				<-hold
			}()
		}
		tids := map[int]bool{}
		for i := 0; i < before+2; i++ {
			tid := <-result
			if tid == 0 || tids[tid] {
				os.Exit(4)
			}
			tids[tid] = true
		}
		close(hold)

		for {
			var in Request
			if ReadFrame(os.Stdin, &in) != nil {
				os.Exit(0)
			}
			switch in.Environment["TEST_MODE"] {
			case "loop":
				for {
				}
			case "pids":
				for range 40 {
					go func() { runtime.LockOSThread(); select {} }()
				}
				select {}
			case "memory":
				for {
					b := make([]byte, 1<<20)
					for i := range b {
						b[i] = 1
					}
					nativeMemory = append(nativeMemory, b)
				}
			}
			if WriteFrame(os.Stdout, Response{CacheHit: true}) != nil {
				os.Exit(1)
			}
		}
	}
	os.Exit(m.Run())
}
func denied() bool {
	fd, e := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if e != unix.EPERM {
		if fd >= 0 {
			unix.Close(fd)
		}
		return false
	}
	fd, e = unix.Open("/executor", unix.O_RDONLY, 0)
	if e != unix.EPERM {
		if fd >= 0 {
			unix.Close(fd)
		}
		return false
	}
	return unix.Kill(1, 0) == unix.EPERM
}
func TestKernelBudgetsAndThreadPolicy(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	if root == "" {
		t.Skip("Linux cgroup prerequisite")
	}
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	s, e := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: self, CgroupRoot: root, MemoryBytes: 64 << 20, MaxSlots: 2, PerTenant: 1, Timeout: 750 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	for _, mode := range []string{"probe", "loop", "memory", "pids", "probe"} {
		start := time.Now()
		_, m, e := s.Invoke(context.Background(), "native", Request{Environment: map[string]string{"TEST_MODE": mode}})
		if mode == "probe" && e != nil {
			t.Fatal("thread syscall-denial probe", e)
		}
		if mode != "probe" && (e == nil || !m.Replaced) {
			t.Fatal("budget not enforced", mode, m, e)
		}
		if mode == "memory" && m.OOMKills == 0 {
			t.Fatal("no kernel OOM evidence", m, e)
		}
		if mode == "loop" && (m.CPUThrottledMicros <= 0 || m.ThrottledPeriods <= 0) {
			t.Fatal("CPU enforcement evidence absent", m)
		}
		if mode == "pids" && m.PIDsDenied <= 0 {
			t.Fatal("PID limit evidence absent", m)
		}
		t.Logf("mode=%s wall=%s measurement=%+v", mode, time.Since(start), m)
	}
}

// Parent counters include all supervisor goroutines, including concurrent hostile
// calls. Reading metrics avoids the stop-the-world cost of runtime.ReadMemStats.
type parentCounters struct {
	cpuMicros         int64
	gcCPU             float64
	cycles, allocated uint64
}

func readParentCounters(t *testing.T) parentCounters {
	t.Helper()
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	samples := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}, {Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(samples)
	return parentCounters{cpuMicros: usage.Utime.Sec*1000000 + usage.Utime.Usec + usage.Stime.Sec*1000000 + usage.Stime.Usec, gcCPU: samples[0].Value.Float64(), cycles: samples[1].Value.Uint64(), allocated: samples[2].Value.Uint64()}
}

func TestNoisyNeighbor(t *testing.T) {
	// One bounded sampler records host scheduling gaps without per-tick log I/O.
	type gap struct {
		at    int64
		nanos int64
	}
	gaps := make([]gap, 0, 4096)
	samplerStop, samplerDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(samplerDone)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		previous := time.Now()
		for {
			select {
			case <-samplerStop:
				return
			case <-ticker.C:
				now := time.Now()
				if now.Sub(previous) > 20*time.Millisecond && len(gaps) < cap(gaps) {
					gaps = append(gaps, gap{now.UnixNano(), int64(now.Sub(previous))})
				}
				previous = now
			}
		}
	}()
	defer func() {
		close(samplerStop)
		<-samplerDone
		for _, g := range gaps {
			t.Logf("scheduler_gap at_ns=%d interval_ns=%d", g.at, g.nanos)
		}
		t.Logf("scheduler_gap retained=%d cap=4096 interval=10ms threshold=20ms", len(gaps))
	}()

	root, binary, fixture := os.Getenv("ROOKLET_TEST_CGROUP"), os.Getenv("ROOKLET_TEST_EXECUTOR"), os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" {
		t.Skip("real Linux experiment prerequisite")
	}
	data, e := os.ReadFile(filepath.Join(filepath.Dir(fixture), "hostile.wasm"))
	if e != nil {
		t.Fatal(e)
	}
	forbidden, e := os.ReadFile(filepath.Join(filepath.Dir(fixture), "forbidden.wasm"))
	if e != nil {
		t.Fatal(e)
	}
	s, e := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: 256 << 20, MaxSlots: 2, PerTenant: 1, Timeout: 5 * time.Second})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	request := func(path string) Request {
		return Request{Wasm: data, Request: abi.Request{Method: "GET", EscapedPath: path}}
	}
	// Establish fresh guest globals/environment and no inherited host environment.
	env := request("/env")
	env.Environment = map[string]string{"APP_GREETING": "tenant-a", "SECRET_API_KEY": "secret-a"}
	out, warmMeasurement, e := s.Invoke(context.Background(), "hostile", env)
	t.Logf("warmup stage=environment fixture_bytes=%d response=%+v measurement=%+v error=%v", len(data), out, warmMeasurement, e)
	if e != nil || string(out.Response.Body) != "tenant-a/secret-a/" {
		t.Fatal("environment", out, e)
	}
	out, warmMeasurement, e = s.Invoke(context.Background(), "hostile", request("/env"))
	t.Logf("warmup stage=environment-reset fixture_bytes=%d response=%+v measurement=%+v error=%v", len(data), out, warmMeasurement, e)
	if e != nil || string(out.Response.Body) != "//" {
		t.Fatal("environment leaked", out, e)
	}
	out, warmMeasurement, e = s.Invoke(context.Background(), "healthy", request("/"))
	t.Logf("warmup stage=healthy fixture_bytes=%d response=%+v measurement=%+v error=%v", len(data), out, warmMeasurement, e)
	if e != nil || string(out.Response.Body) != "1" {
		t.Fatal("warmup", out, e)
	}

	// Direct filesystem use bypasses the SDK and must remain denied.
	if result, measurement, err := s.Invoke(context.Background(), "hostile", request("/files")); err != nil || result.Error != "" {
		t.Fatal("filesystem denial probe", result, measurement, err)
	}
	type interval struct{ start, end int64 }
	for trial := 0; trial < 5; trial++ {
		for _, mode := range []string{"baseline", "loop", "memory", "logs", "forbidden", "compile"} {
			stop := make(chan struct{})
			started := make(chan struct{})
			finished := make(chan struct{})
			var attacks []interval
			var attackErr error
			if mode == "baseline" {
				close(started)
				close(finished)
			} else {
				go func() {
					defer close(finished)
					close(started)
					for attempt := 0; attempt < 100; attempt++ {
						in := request("/" + mode)
						if mode == "memory" {
							in.Wasm = memoryDenialModule()
						}
						if mode == "forbidden" {
							in.Wasm = forbidden
						}
						if mode == "compile" {
							in.Wasm = expensiveModule()
						}
						start := time.Now()
						out, m, e := s.Invoke(context.Background(), "hostile", in)
						end := time.Now()
						attacks = append(attacks, interval{start.UnixNano(), end.UnixNano()})
						switch mode {
						case "loop":
							if e != nil || out.Error != "guest_timeout" {
								attackErr = fmt.Errorf("loop expected timeout: %v %s", e, out.Error)
							}
						case "memory":
							if e != nil || out.Error != "guest_trap" || out.CompileNanos <= 0 {
								attackErr = fmt.Errorf("memory boundary absent: %v %s %+v", e, out.Error, m)
							}
						case "logs":
							if e != nil || out.Error != "tenant_quota_exceeded" {
								attackErr = fmt.Errorf("log quota absent: %v %s", e, out.Error)
							}
						case "forbidden":
							if e != nil || out.Error != "abi_unsupported" {
								attackErr = fmt.Errorf("import policy absent: %v %s", e, out.Error)
							}
						case "compile":
							if out.CompileNanos <= 0 && m.OOMKills == 0 {
								attackErr = fmt.Errorf("compiler not reached: %v %s", e, out.Error)
							}
						}
						t.Logf("hostile trial=%d mode=%s attempt=%d start_ns=%d end_ns=%d wall_us=%d error=%v guest=%s compile_ns=%d peak=%d oom=%d replaced=%v measurement=%+v", trial, mode, attempt, start.UnixNano(), end.UnixNano(), end.Sub(start).Microseconds(), e, out.Error, out.CompileNanos, m.MemoryPeak, m.OOMKills, m.Replaced, m)
						if attackErr != nil {
							return
						}
						select {
						case <-stop:
							return
						default:
						}
					}
				}()
			}
			<-started
			var samples []interval
			for i := 0; i < 30; i++ {
				beforeParent := readParentCounters(t)
				start := time.Now()
				out, m, e := s.Invoke(context.Background(), "healthy", request("/"))
				end := time.Now()
				afterParent := readParentCounters(t)
				samples = append(samples, interval{start.UnixNano(), end.UnixNano()})
				t.Logf("healthy trial=%d mode=%s sample=%d start_ns=%d end_ns=%d wall_us=%d peak=%d fixture_bytes=%d cache_hit=%t decode_ns=%d artifact_ns=%d compile_ns=%d execute_ns=%d frame_read=%+v parent_cpu_us=%d parent_gc_cpu_s=%f parent_gc_cycles=%d parent_alloc_bytes=%d measurement=%+v", trial, mode, i, start.UnixNano(), end.UnixNano(), end.Sub(start).Microseconds(), m.MemoryPeak, len(data), out.CacheHit, out.DecodeNanos, out.ArtifactNanos, out.CompileNanos, out.ExecuteNanos, out.FrameRead, afterParent.cpuMicros-beforeParent.cpuMicros, afterParent.gcCPU-beforeParent.gcCPU, afterParent.cycles-beforeParent.cycles, afterParent.allocated-beforeParent.allocated, m)
				if e != nil || out.Error != "" || string(out.Response.Body) != "1" {
					close(stop)
					<-finished
					t.Fatalf("healthy failed %s: %v %+v", mode, e, out)
				}
				if end.Sub(start) > time.Second {
					close(stop)
					<-finished
					t.Fatal("healthy exceeded preliminary 1s envelope", end.Sub(start))
				}
			}
			close(stop)
			<-finished
			if attackErr != nil {
				t.Fatal(attackErr)
			}
			overlaps := 0
			for _, sample := range samples {
				for _, attack := range attacks {
					if sample.start < attack.end && attack.start < sample.end {
						overlaps++
						break
					}
				}
			}
			if mode != "baseline" && overlaps == 0 {
				t.Fatal("no observed overlap", mode)
			}
			t.Logf("overlap trial=%d mode=%s healthy_samples=%d attacks=%d overlapping=%d", trial, mode, len(samples), len(attacks), overlaps)
		}
	}

}
func leb(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 127)
		n >>= 7
		if n > 0 {
			b |= 128
		}
		out = append(out, b)
		if n == 0 {
			return out
		}
	}
}
func section(id byte, b []byte) []byte {
	return append(append([]byte{id}, leb(uint32(len(b)))...), b...)
}

// A single large valid function creates native compiler work within the 10MiB
// artifact allowance. Process limits, not cooperative cancellation, bound it.
func expensiveModule() []byte {
	b := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	b = append(b, section(1, []byte{1, 0x60, 0, 0})...)
	b = append(b, section(3, []byte{1, 0})...)
	b = append(b, section(7, []byte{1, 6, '_', 's', 't', 'a', 'r', 't', 0, 0})...)
	body := []byte{0}
	for range 500000 {
		body = append(body, 0x41, 1, 0x1a)
	}
	body = append(body, 0xb)
	code := append([]byte{1}, leb(uint32(len(body)))...)
	code = append(code, body...)
	return append(b, section(10, code)...)
}

func TestEvictionFailureQuarantines(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	p := &slot{tenant: "old", ready: ready, retireErr: ErrFailed}
	p.retire.Do(func() {})
	s := &Supervisor{config: Config{MaxSlots: 1, PerTenant: 1}, slots: []*slot{p}}
	if _, e := s.acquire(context.Background(), "new"); e == nil || !s.poisoned {
		t.Fatal("lost cleanup failure", e, s.poisoned)
	}
	if _, e := s.acquire(context.Background(), "another"); e != ErrFailed {
		t.Fatal("quarantine bypass", e)
	}
}

func TestMemoryHeadroom(t *testing.T) {
	root, binary, fixture := os.Getenv("ROOKLET_TEST_CGROUP"), os.Getenv("ROOKLET_TEST_EXECUTOR"), os.Getenv("ROOKLET_TEST_WASM")
	if root == "" {
		t.Skip("Linux prerequisite")
	}
	data, e := os.ReadFile(filepath.Join(filepath.Dir(fixture), "hostile.wasm"))
	if e != nil {
		t.Fatal(e)
	}
	for _, memory := range []int64{128 << 20, 256 << 20} {
		s, e := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: memory, MaxSlots: 2, PerTenant: 1, Timeout: 5 * time.Second})
		if e != nil {
			t.Fatal(e)
		}
		failures := 0
		for i := 0; i < 10; i++ {
			path := "/env"
			if i > 1 {
				path = "/files"
			}
			in := Request{Wasm: data, Request: abi.Request{Method: "GET", EscapedPath: path}}
			out, m, e := s.Invoke(context.Background(), "probe", in)
			t.Logf("headroom memory=%d sample=%d pid=%d cache_hit=%v peak=%d oom=%d cause=%s guest=%s error=%v", memory, i, m.PID, out.CacheHit, m.MemoryPeak, m.OOMKills, m.Cause, out.Error, e)
			if e != nil || out.Error != "" {
				failures++
			}
		}
		if e = s.Close(); e != nil {
			t.Fatal(e)
		}
		if memory == 256<<20 && failures > 0 {
			t.Fatal("production-tier headroom failures", failures)
		}
	}
}

func TestCanceledAdmissionAndIdleEviction(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	if root == "" {
		t.Skip("Linux prerequisite")
	}
	binary, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	s, e := New(Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: 64 << 20, MaxSlots: 1, PerTenant: 1, Timeout: time.Second})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, e = s.Invoke(canceled, "cancelled", Request{}); e == nil || len(s.slots) != 0 {
		t.Fatal("canceled admission created process", e)
	}
	_, a, e := s.Invoke(context.Background(), "a", Request{})
	if e != nil {
		t.Fatal(e)
	}
	_, b, e := s.Invoke(context.Background(), "b", Request{})
	if e != nil || a.PID == b.PID {
		t.Fatal("idle eviction", a, b, e)
	}
	if e = s.Revoke("a"); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.Invoke(context.Background(), "a", Request{}); e != ErrFailed {
		t.Fatal("revoked readmission", e)
	}
	t.Logf("idle process %d replaced by distinct tenant %d; canceled admission and revoked admission denied", a.PID, b.PID)
}

// There is exactly one trap: the requested growth from1 to1025 pages is denied
// by the host's1024-page policy. If growth succeeds, _start returns normally.
func memoryDenialModule() []byte {
	b := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	b = append(b, section(1, []byte{1, 0x60, 0, 0})...)
	b = append(b, section(3, []byte{1, 0})...)
	b = append(b, section(5, []byte{1, 0, 1})...)
	b = append(b, section(7, []byte{1, 6, '_', 's', 't', 'a', 'r', 't', 0, 0})...)
	body := []byte{0, 0x41, 0x80, 0x08, 0x40, 0, 0x41, 0x7f, 0x46, 0x04, 0x40, 0x00, 0x0b, 0x0b}
	code := append([]byte{1}, leb(uint32(len(body)))...)
	code = append(code, body...)
	return append(b, section(10, code)...)
}
func TestGrowthFixtureDiscriminatesLimit(t *testing.T) {
	for _, pages := range []uint32{1024, 2048} {
		c := engine.DefaultConfig()
		c.MemoryPages = pages
		runtime, e := engine.New(c)
		if e != nil {
			t.Fatal(e)
		}
		a, e := engine.NewArtifact(memoryDenialModule(), c.MaxArtifactBytes)
		if e != nil {
			t.Fatal(e)
		}
		p, _, e := runtime.Compile(context.Background(), a, engine.Pure)
		if e != nil {
			t.Fatal(e)
		}
		_, e = p.Call(context.Background(), "_start")
		if pages == 1024 && invocation.ErrorCode(e) != invocation.GuestTrap {
			t.Fatal("growth not denied", e)
		}
		if pages == 2048 && e != nil {
			t.Fatal("fixture traps independently of limit", e)
		}
		p.Close()
		runtime.Close(context.Background())
	}
}

func TestSupervisorCrashRecovery(t *testing.T) {
	root := os.Getenv("ROOKLET_TEST_CGROUP")
	if root == "" {
		t.Skip("Linux prerequisite")
	}
	binary, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	rootBase := filepath.Join(t.TempDir(), "executor-roots")
	child := exec.Command(binary, "supervisor-crash-helper")
	child.Env = append(os.Environ(), "ROOKLET_TEST_CRASH_READY="+ready, "ROOKLET_TEST_EXECUTOR_ROOT="+rootBase)
	if e = child.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	var prior []byte
	deadline := time.Now().Add(5 * time.Second)
	for {
		prior, e = os.ReadFile(ready)
		if e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("crash helper never ready", e)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if e = child.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	_ = child.Wait()
	s, e := New(Config{RootBase: rootBase, Binary: binary, CgroupRoot: root, MemoryBytes: 64 << 20, MaxSlots: 1, PerTenant: 1, Timeout: time.Second})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	groups, e := filepath.Glob(filepath.Join(root, "executor-*"))
	if e != nil || len(groups) != 0 {
		t.Fatal("orphan scopes remain", groups, e)
	}
	_, after, e := s.Invoke(context.Background(), "recovered", Request{})
	if e != nil || strconv.Itoa(after.PID) == string(prior) {
		t.Fatal("recovery failed", after, e)
	}
	t.Logf("SIGKILL supervisor with live tenant PID%s; startup retired orphan scope/root and admitted new PID%d", prior, after.PID)
}

func TestReferenceProcessReplacement(t *testing.T) {
	root, binary, fixture := os.Getenv("ROOKLET_TEST_CGROUP"), os.Getenv("ROOKLET_TEST_EXECUTOR"), os.Getenv("ROOKLET_TEST_WASM")
	if root == "" || binary == "" {
		t.Skip("real Linux prerequisite")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{RootBase: filepath.Join(t.TempDir(), "executor-roots"), Binary: binary, CgroupRoot: root, MemoryBytes: 256 << 20, MaxSlots: 1, PerTenant: 1, Timeout: 5 * time.Second}
	s, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	in := Request{Wasm: data, Request: abi.Request{Method: "GET", EscapedPath: "/"}}
	out, first, err := s.Invoke(context.Background(), "same", in)
	if err != nil || out.Error != "" || first.Exchanges != 3 {
		t.Fatal("cold", out, first, err)
	}
	p := s.slots[0]
	if err = p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-p.done
	_, dead, err := s.Invoke(context.Background(), "same", in)
	if err == nil || !dead.Replaced || dead.Exchanges != 1 {
		t.Fatal("dead transport replayed", dead, err)
	}
	out, replacement, err := s.Invoke(context.Background(), "same", in)
	if err != nil || out.Error != "" || replacement.Exchanges != 3 || replacement.PID == first.PID {
		t.Fatal("replacement", out, replacement, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	out, restart, err := s.Invoke(context.Background(), "same", in)
	if err != nil || out.Error != "" || restart.Exchanges != 3 || restart.PID == replacement.PID {
		t.Fatal("restart", out, restart, err)
	}
	t.Logf("reference cold=%+v failed_transport=%+v replacement=%+v restart=%+v", first, dead, replacement, restart)
}
