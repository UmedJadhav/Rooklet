package engine

import (
	"context"
	"errors"
	"io"
	"os"

	"rooklet.local/rooklet/internal/invocation"
)

// ReadArtifact reads a trusted local path with a hard byte cap and closes its fd
// on every outcome. Local filesystem calls are not interruptible OS operations;
// this is not an upload/network reader. Such readers need their own deadlines.
func ReadArtifact(ctx context.Context, path string, limit int) (Artifact, error) {
	if err := ctx.Err(); err != nil {
		return Artifact{}, contextFailure(err)
	}
	if limit < 8 || limit > 10<<20 {
		return Artifact{}, failure(invocation.InvalidArtifact, errors.New("artifact limit"))
	}
	f, err := os.Open(path)
	if err != nil {
		return Artifact{}, failure(invocation.InvalidArtifact, err)
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(limit) {
		_ = f.Close()
		return Artifact{}, failure(invocation.InvalidArtifact, errors.New("artifact must be a bounded regular file"))
	}
	data, readErr := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	closeErr := f.Close()
	if err := ctx.Err(); err != nil {
		return Artifact{}, contextFailure(err)
	}
	if err := errors.Join(readErr, closeErr); err != nil {
		return Artifact{}, failure(invocation.InvalidArtifact, err)
	}
	return NewArtifact(data, limit)
}
