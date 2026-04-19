package executor

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"runtime"
	"time"

	"rooklet.local/rooklet/internal/engine"
)

// Experiment-only frames never enter the production exchange protocol. Five
// fixed milestones, each at most 256 bytes, contain no artifact or guest data.
type coldStage struct {
	Stage string
	Nanos int64
}

func readColdStage(r io.Reader, expected string) (coldStage, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return coldStage{}, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n == 0 || n > 256 {
		return coldStage{}, ErrFailed
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return coldStage{}, err
	}
	var out coldStage
	if err := json.Unmarshal(data, &out); err != nil || out.Stage != expected || out.Nanos < 0 {
		return coldStage{}, ErrFailed
	}
	return out, nil
}

// runColdStageHelper copies the production executor's cold preparation path.
// Its caller hardens before input; no guest API is invoked, even after compile.
func runColdStageHelper(reader io.Reader, writer io.Writer) error {
	return runColdStageHelperBudget(reader, writer, 5*time.Second)
}

func runColdStageHelperBudget(reader io.Reader, writer io.Writer, budget time.Duration) error {
	if budget != 5*time.Second && budget != 25*time.Second {
		return ErrFailed
	}
	c := engine.DefaultConfig()
	c.MaxConcurrent = 1
	c.CacheEntries = 2
	c.CacheArtifactBytes = 16 << 20
	c.MemoryPages = 1024
	c.CompileTimeout = budget
	c.InvokeTimeout = time.Second
	machine, err := engine.New(c)
	if err != nil {
		return err
	}
	defer machine.Close(context.Background())
	var reference Request
	if err := ReadFrame(reader, &reference); err != nil {
		return err
	}
	if !reference.Prefetch || len(reference.Wasm) != 0 || !ValidArtifactDigest(reference.ArtifactDigest) {
		return ErrFailed
	}
	// The engine is new and has no entries; this represents its confirmed miss.
	if err := WriteFrame(writer, coldStage{Stage: "reference_miss"}); err != nil {
		return err
	}
	var in Request
	var timing FrameTiming
	if err := ReadFrameTimed(reader, &in, &timing); err != nil {
		return err
	}
	if !in.Prefetch || in.ArtifactDigest != reference.ArtifactDigest || !validRequestArtifact(in) || len(in.Wasm) == 0 {
		return ErrFailed
	}
	if err := WriteFrame(writer, coldStage{Stage: "decoded", Nanos: timing.DecodeNanos}); err != nil {
		return err
	}
	start := time.Now()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	artifact, err := engine.NewArtifact(in.Wasm, c.MaxArtifactBytes)
	if err != nil || artifact.Digest() != in.ArtifactDigest {
		return ErrFailed
	}
	if err := WriteFrame(writer, coldStage{Stage: "verified", Nanos: int64(time.Since(start))}); err != nil {
		return err
	}
	if err := WriteFrame(writer, coldStage{Stage: "compile_started"}); err != nil {
		return err
	}
	program, compiled, err := machine.Compile(context.Background(), artifact, engine.FunctionV1)
	if err != nil {
		return err
	}
	program.Close()
	if err := WriteFrame(writer, coldStage{Stage: "compile_finished", Nanos: int64(compiled.Compile)}); err != nil {
		return err
	}
	// Keep the compiled cache alive until the parent samples memory.current.
	// There is no further work or message: owner closure/kill ends this wait.
	var stop [1]byte
	if _, err := reader.Read(stop[:]); err != io.EOF {
		return ErrFailed
	}
	return nil
}
