package executor

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestStartupClassificationPreservesMatchingWithoutErrorText(t *testing.T) {
	original := &os.PathError{Op: "exec", Path: "/private/secret-token", Err: syscall.EACCES}
	wrapped := &startupFailure{stage: "exec", cause: original}
	stage, class := StartupFailure(wrapped)
	if stage != "exec" || class != "permission_denied" {
		t.Fatal(stage, class)
	}
	if !errors.Is(wrapped, os.ErrPermission) {
		t.Fatal("lost error identity")
	}
	var pathError *os.PathError
	if !errors.As(wrapped, &pathError) || pathError != original {
		t.Fatal("lost wrapped error type")
	}
	if strings.Contains(wrapped.Error(), "secret") || strings.Contains(class, "secret") {
		t.Fatal("raw diagnostic leaked")
	}
}
