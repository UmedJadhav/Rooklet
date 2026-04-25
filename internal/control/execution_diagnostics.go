package control

import (
	"rooklet.local/rooklet/internal/executor"
	"time"
)

// ExecutionFailure contains only operator-safe scalar fields. Configure the
// observer once at startup; callbacks must not block. No guest or request data.
type ExecutionFailure struct {
	PreparationComplete                                                                bool
	PreparationNanos, PreparationCompileNanos                                          int64
	ProtocolPhase                                                                      string
	ArtifactMissConfirmed, WorkerTimingsAvailable, WorkerCacheHit, CPUStatsAvailable   bool
	AcquireNanos, FrameWriteNanos, FrameEncodeNanos, PipeWriteNanos, ResponseReadNanos int64
	FrameEncodedBytes, Exchanges                                                       int
	CPUUsageMicros, CPUThrottledMicros, ThrottledPeriods                               int64
	WorkerCompileNanos, WorkerInstantiateNanos, WorkerGuestExecuteNanos                int64
	Stage, Class                                                                       string
	ExitCode                                                                           int
	OOMKills                                                                           int64
}

func (s *Service) executionFailure(stage string, err error, m executor.Measurement) {
	if s.ObserveExecutionFailure == nil {
		return
	}
	now := time.Now().UnixNano()
	last := s.lastExecutionFailure.Load()
	if now-last < int64(time.Second) || !s.lastExecutionFailure.CompareAndSwap(last, now) {
		return
	}
	event := ExecutionFailure{Stage: stage, Class: executor.FailureClass(err)}
	if stage == "executor" || stage == "executor_guest" {
		startup, class := executor.StartupFailure(err)
		if startup != "" {
			event.Stage = "executor_start_" + startup
			event.Class = class
		} else if m.PID > 0 {
			event.Stage = "executor_exchange"
			switch m.Cause {
			case "kernel_oom", "supervisor_deadline_or_cancel", "pipe_closed", "protocol_or_pipe_error", "cleanup_failed":
				event.Class = m.Cause
			}
		} else {
			event.Stage = "executor_admission"
		}
		event.ExitCode = m.ExitCode
		event.OOMKills = m.OOMKills
		event.ProtocolPhase = "unknown"
		switch m.ProtocolPhase {
		case "reference_write", "artifact_write", "reference_response_wait", "artifact_response_wait", "response_received", "completed", "execute_write", "execute_response_wait", "execute_pending":
			event.ProtocolPhase = m.ProtocolPhase
		}
		event.ArtifactMissConfirmed = m.ArtifactMissConfirmed
		event.PreparationComplete, event.PreparationNanos, event.PreparationCompileNanos = m.PreparationComplete, m.PreparationNanos, m.PreparationCompileNanos
		event.AcquireNanos, event.FrameWriteNanos, event.ResponseReadNanos = m.AcquireNanos, m.FrameWriteNanos, m.ResponseReadNanos
		event.FrameEncodeNanos, event.PipeWriteNanos, event.FrameEncodedBytes = m.FrameWrite.EncodeNanos, m.FrameWrite.PipeWriteNanos, m.FrameWrite.Bytes
		event.Exchanges = m.Exchanges
		event.CPUStatsAvailable = m.CPUStatsAvailable
		event.CPUUsageMicros, event.CPUThrottledMicros, event.ThrottledPeriods = m.CPUUsageMicros, m.CPUThrottledMicros, m.ThrottledPeriods
		event.WorkerTimingsAvailable = m.WorkerTimingsAvailable
		if m.WorkerTimingsAvailable {
			event.WorkerCompileNanos, event.WorkerInstantiateNanos, event.WorkerGuestExecuteNanos = m.WorkerCompileNanos, m.WorkerInstantiateNanos, m.WorkerGuestExecuteNanos
			event.WorkerCacheHit = m.WorkerCacheHit
		}
	}
	if stage == "executor_guest" {
		event.Stage = "executor_guest"
		event.Class = "guest_reported_failure"
	}
	s.ObserveExecutionFailure(event)
}
