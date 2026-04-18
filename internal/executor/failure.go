package executor

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
)

// startupFailure preserves error matching while exposing only fixed operator
// classifications. Neither Error nor StartupFailure returns paths or raw errors.
type startupFailure struct {
	stage string
	cause error
}

func (e *startupFailure) Error() string { return "executor startup failed" }
func (e *startupFailure) Unwrap() error { return e.cause }
func StartupFailure(err error) (string, string) {
	var failure *startupFailure
	if errors.As(err, &failure) {
		return failure.stage, FailureClass(failure.cause)
	}
	return "", FailureClass(err)
}
func FailureClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, os.ErrNotExist):
		return "missing_file"
	case errors.Is(err, syscall.ENOMEM):
		return "memory_unavailable"
	case errors.Is(err, syscall.EAGAIN):
		return "resource_unavailable"
	case errors.Is(err, syscall.ENOSYS):
		return "syscall_unavailable"
	case errors.Is(err, syscall.EINVAL):
		return "invalid_argument"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "pipe_closed"
	case errors.Is(err, ErrBusy):
		return "capacity_unavailable"
	case errors.Is(err, ErrFailed):
		return "executor_failed"
	default:
		return "other"
	}
}
