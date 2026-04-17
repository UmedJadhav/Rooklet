//go:build linux && (amd64 || arm64)

package sandbox

import (
	"golang.org/x/sys/unix"
	"testing"
)

func TestTSYNCFailureIsNotSuccess(t *testing.T) {
	if seccompResult(42, 0) == nil {
		t.Fatal("positive failing TID accepted")
	}
	if seccompResult(0, unix.EPERM) == nil {
		t.Fatal("errno accepted")
	}
	if seccompResult(0, 0) != nil {
		t.Fatal("success rejected")
	}
}
