//go:build !linux

package executor

import (
	"context"
	"time"
)

type Config struct {
	Binary, CgroupRoot, RootBase    string
	MemoryBytes                     int64
	MaxSlots, PerTenant             int
	Timeout                         time.Duration
	PreparationTimeout, WarmTimeout time.Duration
	MaxCompilers                    int
}
type Measurement struct {
	PreparationComplete                                                              bool
	PreparationNanos, PreparationCompileNanos                                        int64
	ProtocolPhase                                                                    string
	ArtifactMissConfirmed, WorkerTimingsAvailable, WorkerCacheHit, CPUStatsAvailable bool
	WorkerCompileNanos, WorkerInstantiateNanos, WorkerGuestExecuteNanos              int64
	ArtifactHashNanos                                                                int64
	Exchanges                                                                        int
	FrameWrite                                                                       FrameTiming
	AcquireNanos, FrameWriteNanos, ResponseReadNanos                                 int64
	CPUUsageMicros, CPUThrottledMicros, ThrottledPeriods, MemoryCurrent, PIDsDenied  int64
	Cause                                                                            string
	ExitCode                                                                         int
	PID                                                                              int
	MemoryPeak, OOMKills                                                             int64
	Replaced                                                                         bool
}
type Supervisor struct{}

func New(Config) (*Supervisor, error) { return nil, ErrFailed }
func (*Supervisor) Invoke(context.Context, string, Request) (Response, Measurement, error) {
	return Response{}, Measurement{}, ErrFailed
}
func (*Supervisor) Revoke(string) error { return ErrFailed }
func (*Supervisor) Close() error        { return nil }
