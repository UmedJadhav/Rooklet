package invocation

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestErrorBoundary(t *testing.T) {
	private := errors.New("secret /host/path")
	for _, code := range []Code{InvalidArtifact, InvalidABI, GuestTrap, Timeout, QuotaRejected, WorkerUnavailable, PlatformError} {
		err := &Error{Code: code, Cause: private}
		if got := ErrorCode(fmt.Errorf("wrapped: %w", err)); got != code {
			t.Fatalf("got %s want %s", got, code)
		}
		if strings.Contains(err.Error(), "secret") || !errors.Is(err, private) {
			t.Fatal("private/public boundary failed")
		}
	}
	if ErrorCode(private) != PlatformError || ErrorCode(&Error{Code: "arbitrary"}) != PlatformError {
		t.Fatal("unknown error escaped vocabulary")
	}
}

func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id, err := NewID()
		if err != nil || len(id) != 32 || seen[id] {
			t.Fatalf("invalid or repeated ID %q: %v", id, err)
		}
		seen[id] = true
	}
}
