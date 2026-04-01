// Package invocation defines correlation and public failure vocabulary.
package invocation

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
)

type Code string

const (
	InvalidArtifact   Code = "artifact_invalid"
	InvalidABI        Code = "abi_unsupported"
	GuestTrap         Code = "guest_trap"
	Cancelled         Code = "invocation_cancelled"
	Timeout           Code = "guest_timeout"
	QuotaRejected     Code = "tenant_quota_exceeded"
	WorkerUnavailable Code = "capacity_unavailable"
	PlatformError     Code = "platform_error"
)

// Error keeps a private cause for local diagnosis. Error never exposes that cause.
type Error struct {
	Code  Code
	Cause error
}

func (e *Error) Error() string { return string(e.Code) }
func (e *Error) Unwrap() error { return e.Cause }

// ErrorCode classifies wrapped errors without exposing host paths or diagnostics.
func ErrorCode(err error) Code {
	var failure *Error
	if errors.As(err, &failure) && failure != nil {
		switch failure.Code {
		case InvalidArtifact, InvalidABI, GuestTrap, Cancelled, Timeout, QuotaRejected, WorkerUnavailable, PlatformError:
			return failure.Code
		}
	}
	return PlatformError
}

// NewID creates a platform-owned, opaque 128-bit correlation ID before execution.
// A correlation ID is neither authentication nor an idempotency guarantee.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", &Error{Code: PlatformError, Cause: err}
	}
	return hex.EncodeToString(b[:]), nil
}
