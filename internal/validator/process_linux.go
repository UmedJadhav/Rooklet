//go:build linux

package validator

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"rooklet.local/rooklet/internal/sandbox"
)

type boundedOutput struct {
	b   bytes.Buffer
	max int
}

func (w *boundedOutput) Write(b []byte) (int, error) {
	if len(b) > w.max-w.b.Len() {
		return 0, ErrBudget
	}
	return w.b.Write(b)
}
func (p *Process) run(parent context.Context, mode string, input []byte) (output []byte, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, p.Timeout)
	defer cancel()
	group, err := os.MkdirTemp(p.CgroupRoot, "validation-")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() {
		// The leader has been reaped by Run. Wait for kernel population accounting
		// before removing the cgroup; never hide failed resource retirement.
		_ = os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0600)
		deadline := time.Now().Add(2 * time.Second)
		for {
			events, e := os.ReadFile(filepath.Join(group, "cgroup.events"))
			if e != nil {
				p.quarantine()
				resultErr = ErrUnavailable
				return
			}
			if bytes.Contains(events, []byte("populated 0")) {
				break
			}
			if time.Now().After(deadline) {
				p.quarantine()
				resultErr = ErrUnavailable
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if e := os.Remove(group); e != nil {
			p.quarantine()
			resultErr = ErrUnavailable
		}
	}()
	// These are kernel enforcement knobs, not Go heap hints. Fail closed on any error.
	for name, value := range map[string]string{"memory.max": strconv.FormatInt(p.MemoryBytes, 10), "memory.swap.max": "0", "memory.oom.group": "1", "pids.max": "64", "cpu.max": "100000 100000"} {
		if err = os.WriteFile(filepath.Join(group, name), []byte(value), 0600); err != nil {
			return nil, ErrUnavailable
		}
		readback, e := os.ReadFile(filepath.Join(group, name))
		if e != nil || strings.Join(strings.Fields(string(readback)), " ") != value {
			return nil, ErrUnavailable
		}
	}
	fd, err := os.Open(group)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer fd.Close()
	if os.Geteuid() != 0 {
		return nil, ErrUnavailable
	}
	root, e := os.MkdirTemp("", "rooklet-validator-root-")
	if e != nil {
		return nil, ErrUnavailable
	}
	defer os.RemoveAll(root)
	helper, e := os.ReadFile(p.Binary)
	if e != nil {
		return nil, ErrUnavailable
	}
	if e = sandbox.WriteHelper(filepath.Join(root, "validator"), helper); e != nil {
		return nil, ErrUnavailable
	}
	if e = os.Chmod(root, 0555); e != nil {
		return nil, ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, "/validator", mode)
	cmd.Dir = "/"
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.Stdin = bytes.NewReader(input)
	out := &boundedOutput{max: 2 << 20}
	cmd.Stdout = out
	cmd.Stderr = &boundedOutput{max: 4096}
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Chroot: root, Cloneflags: syscall.CLONE_NEWNET | syscall.CLONE_NEWNS | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | syscall.CLONE_NEWPID, UseCgroupFD: true, CgroupFD: int(fd.Fd()), Setpgid: true, Pdeathsig: syscall.SIGKILL}
	// A root control authority drops the compiler to an unprivileged identity.
	if os.Geteuid() == 0 {
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 65534, Gid: 65534, NoSetGroups: false}
	}
	cmd.Cancel = func() error {
		if err := os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0600); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	err = cmd.Run()
	// Kill descendants before removing the scope even when the leader exited.
	_ = os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0600)
	if ctx.Err() != nil {
		return nil, &Termination{Cause: "deadline"}
	}
	if err != nil {
		events, _ := os.ReadFile(filepath.Join(group, "memory.events"))
		fields := strings.Fields(string(events))
		var kills int64
		for i := 0; i+1 < len(fields); i += 2 {
			if fields[i] == "oom_kill" {
				kills, _ = strconv.ParseInt(fields[i+1], 10, 64)
			}
		}
		if kills > 0 {
			peak, _ := os.ReadFile(filepath.Join(group, "memory.peak"))
			n, _ := strconv.ParseInt(strings.TrimSpace(string(peak)), 10, 64)
			return nil, &Termination{Cause: "memory", OOMKills: kills, MemoryPeak: n}
		}

		if _, ok := err.(*exec.ExitError); ok {
			return nil, ErrRejected
		}
		return nil, ErrUnavailable
	}
	return out.b.Bytes(), nil
}
