//go:build linux

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Build with CGO_ENABLED=0 and run as root on Linux. This isolates only copied
// executable permissions/chroot/UID, not namespace, cgroup or hard-budget gates.
func TestLinuxCopiedHelperExecChild(t *testing.T) {
	if os.Getenv("ROOKLET_TEST_COPIED_EXEC") != "1" {
		return
	}
	if os.Geteuid() != 65534 || os.Getegid() != 65534 {
		t.Fatal("helper did not drop identity")
	}
}
func TestLinuxCopiedHelperInstallationChild(t *testing.T) {
	if os.Getenv("ROOKLET_TEST_INSTALL_EXEC") != "1" {
		return
	}
	syscall.Umask(0027)
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"validator", "executor"} {
		root, err := os.MkdirTemp("", "rooklet-helper-exec-")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { os.Chmod(root, 0700); os.RemoveAll(root) }()
		if err = WriteHelper(filepath.Join(root, name), data); err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(root, 0555); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		command := exec.CommandContext(ctx, "/"+name, "-test.run=^TestLinuxCopiedHelperExecChild$")
		command.Dir = "/"
		command.Env = []string{"ROOKLET_TEST_COPIED_EXEC=1", "GOMAXPROCS=1"}
		command.SysProcAttr = &syscall.SysProcAttr{Chroot: root, Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
		output, err := command.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("unprivileged %s exec: %v\n%s", name, err, output)
		}
	}
}
func TestLinuxCopiedHelperUnprivilegedExec(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires Linux root and a static test binary; no cgroup requirement")
	}
	command := exec.Command(os.Args[0], "-test.run=^TestLinuxCopiedHelperInstallationChild$")
	command.Env = append(os.Environ(), "ROOKLET_TEST_INSTALL_EXEC=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("installation child: %v\n%s", err, output)
	}
}
