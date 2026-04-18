// Package executor owns tenant processes, never multiplexing different tenants
// into a shared address space. Frames are local inherited-pipe messages.
package executor

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"rooklet.local/rooklet/abi"
	"time"
)

var ErrBusy = errors.New("executor_capacity_unavailable")
var ErrFailed = errors.New("executor_failed")

const MaxFrame = 16 << 20
const MaxArtifact = 10 << 20

func ValidArtifactDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, c := range digest {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Environment is host-approved immutable configuration, never request headers.
type Request struct {
	Prefetch       bool
	Wasm           []byte
	ArtifactDigest string
	Request        abi.Request
	Environment    map[string]string
}
type Response struct {
	InstantiateNanos, GuestExecuteNanos      int64
	GuestMemoryBytes                         uint64
	AllocationBytes                          uint64
	CacheBytes                               int
	Logs                                     []byte
	FrameRead                                FrameTiming
	CompileNanos                             int64
	DecodeNanos, ArtifactNanos, ExecuteNanos int64
	Response                                 abi.Response
	Error                                    string
	PID                                      int
	CacheHit                                 bool
	ArtifactMissing                          bool
}

// FrameTiming contains scalar wall durations. HeaderReadNanos includes idle time
// awaiting a request; it is not per-invocation processing cost.
type FrameTiming struct {
	EncodeNanos, PipeWriteNanos                                int64
	HeaderReadNanos, AllocateNanos, BodyReadNanos, DecodeNanos int64
	Bytes                                                      int
}

func WriteFrame(w io.Writer, v any) error {
	return WriteFrameTimed(w, v, nil)
}
func WriteFrameTimed(w io.Writer, v any, timing *FrameTiming) error {
	if timing == nil {
		timing = &FrameTiming{}
	}
	start := time.Now()
	b, e := json.Marshal(v)
	timing.EncodeNanos = int64(time.Since(start))
	timing.Bytes = len(b)
	if e != nil {
		return e
	}
	if len(b) > MaxFrame {
		return ErrFailed
	}
	start = time.Now()
	defer func() { timing.PipeWriteNanos = int64(time.Since(start)) }()
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	if _, e = w.Write(n[:]); e != nil {
		return e
	}
	_, e = w.Write(b)
	return e
}
func ReadFrame(r io.Reader, v any) error {
	return ReadFrameTimed(r, v, nil)
}

// ReadFrameTimed separates header wait, buffer allocation, body transfer and decode.
func ReadFrameTimed(r io.Reader, v any, timing *FrameTiming) error {
	if timing == nil {
		timing = &FrameTiming{}
	}
	start := time.Now()
	var n [4]byte
	_, e := io.ReadFull(r, n[:])
	timing.HeaderReadNanos = int64(time.Since(start))
	if e != nil {
		return e
	}
	size := binary.BigEndian.Uint32(n[:])
	if size == 0 || size > MaxFrame {
		return ErrFailed
	}
	timing.Bytes = int(size)
	start = time.Now()
	b := make([]byte, int(size))
	timing.AllocateNanos = int64(time.Since(start))
	start = time.Now()
	_, e = io.ReadFull(r, b)
	timing.BodyReadNanos = int64(time.Since(start))
	if e != nil {
		return e
	}
	start = time.Now()
	err := json.Unmarshal(b, v)
	timing.DecodeNanos = int64(time.Since(start))
	return err
}

func validResponse(out Response) bool {
	// Only this empty pre-execution response authorizes a bytes retry. Any
	// ambiguous response is a protocol failure, never a replay instruction.
	if out.ArtifactMissing && (out.Error != "" || out.CacheHit || out.CompileNanos != 0 || !validPreparedResponse(out)) {
		return false
	}

	if out.FrameRead.HeaderReadNanos < 0 || out.FrameRead.AllocateNanos < 0 || out.FrameRead.BodyReadNanos < 0 || out.FrameRead.DecodeNanos < 0 || out.FrameRead.Bytes < 0 || out.FrameRead.Bytes > MaxFrame {
		return false
	}
	if out.InstantiateNanos < 0 || out.GuestExecuteNanos < 0 || out.CacheBytes < 0 || out.CacheBytes > 16<<20 || out.GuestMemoryBytes > 64<<20 {
		return false
	}
	if len(out.Logs) > 64<<10 || out.CompileNanos < 0 || out.DecodeNanos < 0 || out.ArtifactNanos < 0 || out.ExecuteNanos < 0 {
		return false
	}
	switch out.Error {
	case "", "artifact_invalid", "abi_unsupported", "guest_trap", "invocation_cancelled", "guest_timeout", "tenant_quota_exceeded", "capacity_unavailable", "platform_error":
		return true
	}
	return false
}

// Preparation cannot carry guest output or execution evidence, even on error.
func validPreparedResponse(out Response) bool {
	return out.ExecuteNanos == 0 && out.InstantiateNanos == 0 && out.GuestExecuteNanos == 0 && out.GuestMemoryBytes == 0 && len(out.Logs) == 0 && out.Response.Status == 0 && len(out.Response.Body) == 0 && len(out.Response.Headers) == 0
}
