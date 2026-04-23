//go:build linux

package validator

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Recover retires scopes abandoned by a crashed control process. The caller must
// hold its exclusive control-authority lock and use a dedicated cgroup root.
func (p *Process) Recover(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active != 0 {
		return ErrUnavailable
	}
	entries, err := os.ReadDir(p.CgroupRoot)
	if err != nil {
		return ErrUnavailable
	}
	if len(entries) > 4096 {
		return ErrUnavailable
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "validation-") {
			continue
		}
		group := filepath.Join(p.CgroupRoot, e.Name())
		if err = os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0600); err != nil {
			return ErrUnavailable
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			b, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
			if err != nil {
				return ErrUnavailable
			}
			if bytes.Contains(b, []byte("populated 0")) {
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				return ErrUnavailable
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err = os.Remove(group); err != nil {
			return ErrUnavailable
		}
	}
	p.poisoned = false
	return nil
}
