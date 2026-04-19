//go:build linux

package executor

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxExecutorRootLayout(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires Linux root for ownership and /run lock test; no cgroups or guest execution")
	}
	parent := t.TempDir()
	base := filepath.Join(parent, "roots")
	groups := filepath.Join(parent, "groups")
	if err := os.Mkdir(groups, 0700); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Binary: binary, RootBase: base, CgroupRoot: groups, MemoryBytes: 64 << 20, MaxSlots: 1, PerTenant: 1, Timeout: time.Second}
	first, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	lock := first.lock.Name()
	defer os.Remove(lock)
	if filepath.Dir(first.root) != base || filepath.Dir(lock) != "/run/rooklet-executor" {
		t.Fatal("helper or lock in wrong authority")
	}
	if _, err = New(config); !errors.Is(err, ErrBusy) {
		t.Fatal("live ownership bypass", err)
	}
	if err = os.WriteFile(filepath.Join(first.root, "stale"), []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	// Simulate a crashed supervisor releasing its lock but leaving helper state.
	if err = first.lock.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(second.root, "stale")); !os.IsNotExist(err) {
		t.Fatal("stale owned root retained")
	}
	if err = second.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(second.root); !os.IsNotExist(err) {
		t.Fatal("root not retired")
	}
	foreign := filepath.Join(parent, "foreign")
	if err = os.Mkdir(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(foreign, "sentinel")
	if err = os.WriteFile(sentinel, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "alias")
	if err = os.Symlink(foreign, link); err != nil {
		t.Fatal(err)
	}
	if err = prepareRootBase(filepath.Join(link, "new-root")); err == nil {
		t.Fatal("symlink ancestor accepted")
	}
	if _, err = os.Stat(filepath.Join(foreign, "new-root")); !os.IsNotExist(err) {
		t.Fatal("rejection mutated foreign target")
	}
	if data, _ := os.ReadFile(sentinel); string(data) != "unchanged" {
		t.Fatal("foreign sentinel changed")
	}
	if err = os.Chmod(foreign, 0777); err != nil {
		t.Fatal(err)
	}
	if err = prepareRootBase(filepath.Join(foreign, "new-root")); err == nil {
		t.Fatal("writable ancestor accepted")
	}
	if _, err = os.Stat(filepath.Join(foreign, "new-root")); !os.IsNotExist(err) {
		t.Fatal("untrusted ancestor mutated")
	}
	if err = os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	if err = prepareRootBase(base); err == nil {
		t.Fatal("nonprivate base accepted")
	}
}

func TestLinuxNoexecRootRejected(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires Linux root")
	}
	var filesystem unix.Statfs_t
	if err := unix.Statfs("/run", &filesystem); err != nil {
		t.Fatal(err)
	}
	if filesystem.Flags&unix.ST_NOEXEC == 0 {
		t.Skip("/run is not noexec; no mount changes made")
	}
	base, err := os.MkdirTemp("/run", "rooklet-noexec-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(base)
	if err = prepareRootBase(base); !errors.Is(err, ErrRootNoExec) {
		t.Fatal("noexec root not rejected", err)
	}
}
