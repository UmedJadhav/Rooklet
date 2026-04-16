//go:build linux || darwin

package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestHelperPermissionsChild(t *testing.T) {
	value := os.Getenv("ROOKLET_TEST_HELPER_UMASK")
	if value == "" {
		return
	}
	mask, err := strconv.ParseUint(value, 8, 32)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Umask(int(mask)) // Child process only; the parent and host umask are unchanged.
	root, err := os.MkdirTemp(t.TempDir(), "private-root-")
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private.key")
	if err = os.WriteFile(private, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"validator", "executor"} {
		path := filepath.Join(root, name)
		if err = WriteHelper(path, []byte("nonsecret executable")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0555 {
			t.Fatalf("helper mode: %v %v", info, err)
		}
		if err = WriteHelper(path, []byte("replace")); err == nil {
			t.Fatal("existing helper overwritten")
		}
		contents, _ := os.ReadFile(path)
		if !bytes.Equal(contents, []byte("nonsecret executable")) {
			t.Fatal("existing helper changed")
		}
	}
	info, _ := os.Stat(root)
	if info.Mode().Perm() != 0700 {
		t.Fatal("private root permissions widened")
	}
	info, _ = os.Stat(private)
	if info.Mode().Perm() != 0600 {
		t.Fatal("private key permissions changed")
	}
	link := filepath.Join(root, "link")
	if err = os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err = WriteHelper(link, []byte("replace")); err == nil {
		t.Fatal("symlink followed")
	}
	contents, _ := os.ReadFile(private)
	if string(contents) != "synthetic" {
		t.Fatal("private file modified")
	}
}

func TestHelperCopyPermissions(t *testing.T) {
	for _, mask := range []string{"027", "077"} {
		t.Run(mask, func(t *testing.T) {
			child := exec.Command(os.Args[0], "-test.run=^TestHelperPermissionsChild$")
			child.Env = append(os.Environ(), "ROOKLET_TEST_HELPER_UMASK="+mask)
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("permission child failed: %v\n%s", err, output)
			}
		})
	}
}
