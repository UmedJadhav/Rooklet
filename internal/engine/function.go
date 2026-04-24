package engine

import (
	"context"
	"errors"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/invocation"
)

// FunctionResult contains validated HTTP output, separate untrusted stderr, and
// timings. Raw stdout and decoder internals never escape the function boundary.
type FunctionResult struct {
	Response abi.Response
	Stderr   []byte
	Timings  Timings
}

// Invoke accepts host-created metadata separately from tenant headers. The host
// must establish invocation identity; correlation is not authentication. Caller
// slices must remain unchanged until this call returns. No retries are performed.
func (p *Program) Invoke(ctx context.Context, request abi.Request) (FunctionResult, error) {
	return p.InvokeEnvironment(ctx, request, nil)
}

// InvokeEnvironment accepts only host-approved immutable configuration/secret
// versions. The caller must authorize this map; it never comes from HTTP input.
func (p *Program) InvokeEnvironment(ctx context.Context, request abi.Request, environment map[string]string) (FunctionResult, error) {
	if p.profile != FunctionV1 {
		return FunctionResult{}, failure(invocation.InvalidABI, abi.ErrUnsupported)
	}
	if request.Metadata.DeadlineUnixMilli < 0 {
		return FunctionResult{}, frameFailure(abi.ErrMalformed)
	}
	ctx, cancel := context.WithTimeout(ctx, p.engine.config.InvokeTimeout)
	defer cancel()
	if request.Metadata.DeadlineUnixMilli > 0 {
		var deadlineCancel context.CancelFunc
		ctx, deadlineCancel = context.WithDeadline(ctx, time.UnixMilli(request.Metadata.DeadlineUnixMilli))
		defer deadlineCancel()
	}
	if err := ctx.Err(); err != nil {
		return FunctionResult{}, contextFailure(err)
	}
	deadline, _ := ctx.Deadline()
	request.Metadata.DeadlineUnixMilli = deadline.UnixMilli()
	input, err := abi.EncodeRequest(request)
	if err != nil {
		return FunctionResult{}, frameFailure(err)
	}
	result, err := p.runEnvironment(ctx, input, environment)
	if err != nil {
		return FunctionResult{}, err
	}
	response, err := abi.DecodeResponse(result.Stdout)
	if err != nil {
		return FunctionResult{}, frameFailure(err)
	}
	if err := ctx.Err(); err != nil {
		return FunctionResult{}, contextFailure(err)
	}
	return FunctionResult{Response: response, Stderr: result.Stderr, Timings: result.Timings}, nil
}
func frameFailure(err error) error {
	code := invocation.PlatformError
	if errors.Is(err, abi.ErrUnsupported) {
		code = invocation.InvalidABI
	}
	return failure(code, err)
}
