//go:build linux

package executor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"rooklet.local/rooklet/internal/sandbox"
)

type Config struct {
	Binary, CgroupRoot, RootBase    string
	MemoryBytes                     int64
	MaxSlots, PerTenant             int
	Timeout                         time.Duration
	PreparationTimeout, WarmTimeout time.Duration
	MaxCompilers                    int
}
type Supervisor struct {
	mu               sync.Mutex
	config           Config
	compileSlots     chan struct{}
	slots            []*slot
	closed, poisoned bool
	lock             *os.File
	root             string
	revoked          map[string]bool
}
type slot struct {
	ready               chan struct{}
	revoked             bool
	tenant, group, root string
	cmd                 *exec.Cmd
	in                  io.WriteCloser
	out                 io.ReadCloser
	done                chan struct{}
	busy                bool
	retire              sync.Once
	retireErr           error
	pid                 int
}
type Measurement struct {
	PreparationComplete                                                              bool
	PreparationNanos, PreparationCompileNanos                                        int64
	ProtocolPhase                                                                    string
	ArtifactMissConfirmed, WorkerTimingsAvailable, WorkerCacheHit, CPUStatsAvailable bool
	WorkerCompileNanos, WorkerInstantiateNanos, WorkerGuestExecuteNanos              int64
	ArtifactHashNanos                                                                int64
	Exchanges                                                                        int
	FrameWrite                                                                       FrameTiming
	AcquireNanos, FrameWriteNanos, ResponseReadNanos                                 int64
	CPUUsageMicros, CPUThrottledMicros, ThrottledPeriods, MemoryCurrent, PIDsDenied  int64
	Cause                                                                            string
	ExitCode                                                                         int
	PID                                                                              int
	MemoryPeak, OOMKills                                                             int64
	Replaced                                                                         bool
}

var tenantID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

func New(c Config) (*Supervisor, error) {
	preparation, warm, compilers, limitErr := c.phaseLimits()
	if limitErr != nil {
		return nil, limitErr
	}
	c.PreparationTimeout, c.WarmTimeout, c.MaxCompilers = preparation, warm, compilers
	if !filepath.IsAbs(c.Binary) || !filepath.IsAbs(c.RootBase) || !filepath.IsAbs(c.CgroupRoot) || c.MemoryBytes < 64<<20 || c.MemoryBytes > 512<<20 || c.MaxSlots < 1 || c.MaxSlots > 4 || c.PerTenant < 1 || c.PerTenant > c.MaxSlots || c.Timeout <= 0 || c.Timeout > 10*time.Second || os.Geteuid() != 0 {
		return nil, ErrFailed
	}
	if e := prepareRootBase(c.RootBase); e != nil {
		return nil, e
	}
	if e := os.MkdirAll("/run/rooklet-executor", 0700); e != nil {
		return nil, e
	}
	if e := ownedRootDirectory("/run/rooklet-executor", true); e != nil {
		return nil, e
	}
	lockPath := fmt.Sprintf("/run/rooklet-executor/%x.lock", sha256.Sum256([]byte(c.CgroupRoot)))
	lock, e := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		lock.Close()
		return nil, ErrBusy
	}
	s := &Supervisor{config: c, lock: lock, revoked: map[string]bool{}, compileSlots: make(chan struct{}, c.MaxCompilers)}
	// Ownership is dedicated: startup retires orphan scopes before admitting.
	entries, e := os.ReadDir(c.CgroupRoot)
	if e != nil {
		lock.Close()
		return nil, e
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "executor-") {
			if e = retireGroup(filepath.Join(c.CgroupRoot, entry.Name())); e != nil {
				lock.Close()
				return nil, e
			}
		}
	}
	s.root = filepath.Join(c.RootBase, filepath.Base(lockPath)+".root")
	if e = os.RemoveAll(s.root); e != nil {
		lock.Close()
		return nil, e
	}
	if e = os.Mkdir(s.root, 0700); e != nil {
		lock.Close()
		return nil, e
	}
	file, e := os.Open(c.Binary)
	if e != nil {
		lock.Close()
		return nil, e
	}
	data, e := io.ReadAll(io.LimitReader(file, 64<<20+1))
	file.Close()
	if e != nil || len(data) > 64<<20 {
		lock.Close()
		return nil, ErrFailed
	}
	if e = sandbox.WriteHelper(filepath.Join(s.root, "executor"), data); e != nil {
		lock.Close()
		return nil, e
	}
	if e = os.Chmod(s.root, 0555); e != nil {
		lock.Close()
		return nil, e
	}
	return s, nil
}
func (s *Supervisor) acquire(ctx context.Context, tenant string) (*slot, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	for !s.mu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Microsecond):
		}
	}
	if s.closed || s.poisoned || s.revoked[tenant] || !tenantID.MatchString(tenant) {
		s.mu.Unlock()
		return nil, ErrFailed
	}
	count := 0
	for _, p := range s.slots {
		if p.tenant == tenant {
			count++
			if !p.busy {
				p.busy = true
				s.mu.Unlock()
				return p, nil
			}
		}
	}
	if count >= s.config.PerTenant {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	var victim *slot
	if len(s.slots) >= s.config.MaxSlots {
		for i, p := range s.slots {
			if !p.busy {
				victim = p
				s.slots = append(s.slots[:i], s.slots[i+1:]...)
				break
			}
		}
		if victim == nil {
			s.mu.Unlock()
			return nil, ErrBusy
		}
	}
	p := &slot{tenant: tenant, busy: true, ready: make(chan struct{}), done: make(chan struct{}), root: s.root}
	s.slots = append(s.slots, p)
	s.mu.Unlock()
	var err error
	if victim != nil {
		victim.stop()
		err = victim.retireErr
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = s.start(ctx, p)
	}
	close(p.ready)
	if err != nil {
		p.stop()
		s.mu.Lock()
		s.remove(p)
		if p.retireErr != nil || (victim != nil && victim.retireErr != nil) {
			s.poisoned = true
		}
		s.mu.Unlock()
		return nil, err
	}
	if e := ctx.Err(); e != nil {
		p.stop()
		s.mu.Lock()
		s.remove(p)
		if p.retireErr != nil {
			s.poisoned = true
		}
		s.mu.Unlock()
		return nil, e
	}
	return p, nil
}
func (s *Supervisor) remove(p *slot) {
	for i, candidate := range s.slots {
		if candidate == p {
			s.slots = append(s.slots[:i], s.slots[i+1:]...)
			return
		}
	}
}
func (s *Supervisor) start(ctx context.Context, p *slot) (err error) {
	stage := "context"
	defer func() {
		if err != nil {
			err = &startupFailure{stage: stage, cause: err}
		}
	}()
	if err = ctx.Err(); err != nil {
		return err
	}
	stage = "cgroup_create"
	p.group, err = os.MkdirTemp(s.config.CgroupRoot, "executor-")
	if err != nil {
		return err
	}
	stage = "cgroup_configure"
	for name, value := range map[string]string{"memory.max": strconv.FormatInt(s.config.MemoryBytes, 10), "memory.swap.max": "0", "memory.oom.group": "1", "pids.max": "32", "cpu.max": "50000 100000"} {
		if err = os.WriteFile(filepath.Join(p.group, name), []byte(value), 0600); err != nil {
			return err
		}
		var b []byte
		b, err = os.ReadFile(filepath.Join(p.group, name))
		if err != nil || strings.Join(strings.Fields(string(b)), " ") != value {
			return ErrFailed
		}
	}
	stage = "cgroup_open"
	group, e := os.Open(p.group)
	if e != nil {
		return e
	}
	defer group.Close()
	p.cmd = exec.Command("/executor")
	p.cmd.Env = []string{"GOMAXPROCS=1"}
	p.cmd.Dir = "/"
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Chroot: p.root, Cloneflags: unix.CLONE_NEWNET | unix.CLONE_NEWNS | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWPID, UseCgroupFD: true, CgroupFD: int(group.Fd()), Pdeathsig: syscall.SIGKILL, Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	stage = "stdin_pipe"
	if p.in, err = p.cmd.StdinPipe(); err != nil {
		return err
	}
	stage = "stdout_pipe"
	if p.out, err = p.cmd.StdoutPipe(); err != nil {
		p.in.Close()
		return err
	}
	// No guest-controlled stderr sink or secret-bearing diagnostic buffering.
	p.cmd.Stderr = io.Discard
	stage = "exec"
	if err = p.cmd.Start(); err != nil {
		p.in.Close()
		p.out.Close()
		return err
	}
	p.pid = p.cmd.Process.Pid
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	return nil
}
func (s *Supervisor) Invoke(ctx context.Context, tenant string, in Request) (Response, Measurement, error) {
	if !validRequestArtifact(in) {
		return Response{}, Measurement{}, ErrFailed
	}
	ctx, cancel := context.WithTimeout(ctx, s.config.Timeout)
	defer cancel()
	acquireStart := time.Now()
	acquireCtx := ctx
	stopAcquire := func() {}
	if limit := min(s.config.PreparationTimeout, s.config.WarmTimeout); limit > 0 {
		acquireCtx, stopAcquire = context.WithTimeout(ctx, limit)
	}
	p, e := s.acquire(acquireCtx, tenant)
	stopAcquire()
	acquireNanos := int64(time.Since(acquireStart))
	if e != nil {
		return Response{}, Measurement{AcquireNanos: acquireNanos}, e
	}
	before := p.measure()
	permitHeld := false
	releaseCompile := func() {
		if permitHeld {
			<-s.compileSlots
			permitHeld = false
		}
	}
	// Error paths release only after retirement or supervisor quarantine below.
	defer releaseCompile()
	out, transfer, e := exchangePrepared(ctx, p.in, p.out, in, exchangePolicy{
		started: acquireStart, preparation: s.config.PreparationTimeout, warm: s.config.WarmTimeout,
		interrupt: func() {
			_ = os.WriteFile(filepath.Join(p.group, "cgroup.kill"), []byte("1"), 0600)
			_ = p.cmd.Process.Kill()
			p.in.Close()
			p.out.Close()
		},
		acquireCompile: func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			select {
			case s.compileSlots <- struct{}{}:
				permitHeld = true
				return nil
			default:
				return ErrBusy
			}
		},
		releaseCompile: releaseCompile,
		beforeExecute: func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if p.revoked || s.closed || s.poisoned {
				return ErrFailed
			}
			return ctx.Err()
		},
	})
	broken := e != nil || out.Error != ""
	m := p.measure()
	m.ProtocolPhase, m.ArtifactMissConfirmed = transfer.phase, transfer.artifactMiss
	m.PreparationComplete, m.PreparationNanos, m.PreparationCompileNanos = transfer.prepared, transfer.preparationNanos, transfer.compileNanos
	m.WorkerTimingsAvailable = transfer.responseReceived && !out.ArtifactMissing
	if m.WorkerTimingsAvailable {
		m.WorkerCompileNanos, m.WorkerInstantiateNanos, m.WorkerGuestExecuteNanos = out.CompileNanos, out.InstantiateNanos, out.GuestExecuteNanos
		m.WorkerCacheHit = out.CacheHit
	}
	m.CPUStatsAvailable = m.CPUStatsAvailable && before.CPUStatsAvailable
	m.FrameWrite = transfer.frameWrite
	m.ArtifactHashNanos, m.Exchanges = transfer.hashNanos, transfer.exchanges
	m.AcquireNanos, m.FrameWriteNanos, m.ResponseReadNanos = acquireNanos, transfer.writeNanos, transfer.readNanos
	m.CPUUsageMicros -= before.CPUUsageMicros
	m.CPUThrottledMicros -= before.CPUThrottledMicros
	m.ThrottledPeriods -= before.ThrottledPeriods
	m.Replaced = broken
	if broken {
		switch {
		case m.OOMKills > 0:
			m.Cause = "kernel_oom"
		case ctx.Err() != nil || errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled):
			m.Cause = "supervisor_deadline_or_cancel"
		case out.Error != "":
			m.Cause = out.Error
		case errors.Is(e, io.EOF) || errors.Is(e, io.ErrUnexpectedEOF):
			m.Cause = "pipe_closed"
		default:
			m.Cause = "protocol_or_pipe_error"
		}
		p.stop()
		if p.retireErr != nil {
			m.Cause = "cleanup_failed"
		}
		select {
		case <-p.done:
			if p.cmd.ProcessState != nil {
				m.ExitCode = p.cmd.ProcessState.ExitCode()
			}
		default:
		}
	}
	s.mu.Lock()
	if p.revoked {
		e = ErrFailed
	}
	if broken {
		for i, candidate := range s.slots {
			if candidate == p {
				s.slots = append(s.slots[:i], s.slots[i+1:]...)
				break
			}
		}
		if p.retireErr != nil {
			s.poisoned = true
		}
	} else {
		p.busy = false
	}
	s.mu.Unlock()
	if e != nil {
		if errors.Is(e, ErrBusy) {
			return Response{}, m, ErrBusy
		}
		return Response{}, m, fmt.Errorf("%w: invocation terminated", ErrFailed)
	}
	return out, m, nil
}
func (p *slot) measure() Measurement {
	m := Measurement{PID: p.pid}
	b, _ := os.ReadFile(filepath.Join(p.group, "memory.peak"))
	m.MemoryPeak, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	b, _ = os.ReadFile(filepath.Join(p.group, "memory.events"))
	fields := strings.Fields(string(b))
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == "oom_kill" {
			m.OOMKills, _ = strconv.ParseInt(fields[i+1], 10, 64)
		}
	}
	current, _ := os.ReadFile(filepath.Join(p.group, "memory.current"))
	m.MemoryCurrent, _ = strconv.ParseInt(strings.TrimSpace(string(current)), 10, 64)
	cpuFields := 0
	for _, file := range []string{"cpu.stat", "pids.events"} {
		data, _ := os.ReadFile(filepath.Join(p.group, file))
		fields := strings.Fields(string(data))
		for i := 0; i+1 < len(fields); i += 2 {
			n, parseErr := strconv.ParseInt(fields[i+1], 10, 64)
			if parseErr != nil {
				continue
			}
			switch fields[i] {
			case "usage_usec":
				m.CPUUsageMicros = n
				if file == "cpu.stat" {
					cpuFields++
				}
			case "throttled_usec":
				m.CPUThrottledMicros = n
				if file == "cpu.stat" {
					cpuFields++
				}
			case "nr_throttled":
				m.ThrottledPeriods = n
				if file == "cpu.stat" {
					cpuFields++
				}
			case "max":
				if file == "pids.events" {
					m.PIDsDenied = n
				}
			}
		}
	}
	m.CPUStatsAvailable = cpuFields == 3
	return m
}
func (p *slot) stop() {
	<-p.ready
	p.retire.Do(func() {
		if p.group != "" {
			_ = os.WriteFile(filepath.Join(p.group, "cgroup.kill"), []byte("1"), 0600)
		}
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
			p.in.Close()
			p.out.Close()
			select {
			case <-p.done:
			case <-time.After(2 * time.Second):
				p.retireErr = ErrFailed
				return
			}
		}
		if p.group != "" {
			p.retireErr = retireGroup(p.group)
		}
	})
}
func retireGroup(group string) error {
	if e := os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0600); e != nil {
		return e
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, e := os.ReadFile(filepath.Join(group, "cgroup.events"))
		if e != nil {
			return e
		}
		if strings.Contains(string(b), "populated 0") {
			return os.Remove(group)
		}
		if time.Now().After(deadline) {
			return ErrFailed
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Revoke drains an entire tenant address space before returning. Callers must
// durably disable authority first; this method does not grant future admission.
func (s *Supervisor) Revoke(tenant string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked == nil {
		s.revoked = map[string]bool{}
	}
	if len(s.revoked) >= 1024 && !s.revoked[tenant] {
		s.poisoned = true
		return ErrFailed
	}
	s.revoked[tenant] = true
	var err error
	kept := s.slots[:0]
	for _, p := range s.slots {
		if p.tenant == tenant {
			p.revoked = true
			p.stop()
			err = errors.Join(err, p.retireErr)
		} else {
			kept = append(kept, p)
		}
	}
	s.slots = kept
	if err != nil {
		s.poisoned = true
	}
	return err
}
func (s *Supervisor) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	var e error
	for _, p := range s.slots {
		p.stop()
		e = errors.Join(e, p.retireErr)
	}
	s.slots = nil
	if e == nil {
		e = os.RemoveAll(s.root)
	}
	if s.lock != nil {
		e = errors.Join(e, s.lock.Close())
		s.lock = nil
	}
	return e
}
