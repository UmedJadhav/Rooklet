//go:build linux

package executor

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"syscall"
)

var ErrRootNoExec = errors.New("executor_root_noexec")

// RootBase is explicit operator configuration. Only root-owned, private bases
// with trusted ancestors are allowed; existing symlinks are never followed.
// /run retains locks, not executable bytes. No mount permissions are modified.
func prepareRootBase(base string) error {
	if !filepath.IsAbs(base) || filepath.Clean(base) != base || base == "/" {
		return ErrFailed
	}
	// Validate existing ancestors before creating anything under them.
	for path := filepath.Dir(base); ; path = filepath.Dir(path) {
		if err := ownedRootDirectory(path, false); err != nil {
			return err
		}
		if path == "/" {
			break
		}
	}
	if err := os.Mkdir(base, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := ownedRootDirectory(base, true); err != nil {
		return err
	}
	var filesystem unix.Statfs_t
	if err := unix.Statfs(base, &filesystem); err != nil {
		return err
	}
	if filesystem.Flags&unix.ST_NOEXEC != 0 {
		return ErrRootNoExec
	}
	return nil
}

func ownedRootDirectory(path string, private bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != 0 {
		return ErrFailed
	}
	if private {
		if info.Mode().Perm() != 0700 {
			return ErrFailed
		}
	} else if info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
		return ErrFailed
	}
	return nil
}
