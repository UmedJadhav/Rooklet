package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/executor"
	"strings"
	"testing"
)

type failingExecution struct{ guest bool }

func (failingExecution) Revoke(string) error { return nil }
func (f failingExecution) Invoke(context.Context, string, executor.Request) (executor.Response, executor.Measurement, error) {
	if f.guest {
		return executor.Response{Error: "guest_trap"}, executor.Measurement{}, nil
	}
	return executor.Response{Logs: []byte("secret guest log")}, executor.Measurement{PID: 42, Cause: "secret guest error", ExitCode: 2}, errors.New("secret raw error")
}
func TestExecutionDiagnosticsStagesAndRedaction(t *testing.T) {
	for _, stage := range []string{"artifact_fetch", "environment", "executor_exchange", "executor_guest"} {
		t.Run(stage, func(t *testing.T) {
			s, sc := service(t)
			ctx := context.Background()
			if err := s.Store.CreateEndpoint(ctx, sc, "endpoint", "ep"); err != nil {
				t.Fatal(err)
			}
			if err := s.Store.CreateVersion(ctx, sc, "config", "config", "{}", "config"); err != nil {
				t.Fatal(err)
			}
			ready(t, s, sc, "code")
			r := release(t, s, sc, "release", "code")
			s.Executor = failingExecution{guest: stage == "executor_guest"}
			if stage == "artifact_fetch" {
				r.Artifact = "missing"
			}
			if stage == "environment" {
				r.Config = "missing"
			}
			var events []ExecutionFailure
			s.ObserveExecutionFailure = func(event ExecutionFailure) { events = append(events, event) }
			_, err := s.execute(ctx, sc, r, abi.Request{Method: "GET", EscapedPath: "/"})
			if err == nil || len(events) != 1 || events[0].Stage != stage {
				t.Fatal(err, events)
			}
			encoded, _ := json.Marshal(events)
			if strings.Contains(string(encoded), "secret") {
				t.Fatal("raw data in event")
			}
			response := httptest.NewRecorder()
			reply(response, nil, err)
			if strings.Contains(response.Body.String(), "secret") {
				t.Fatal("raw data in customer error")
			}
			s.executionFailure("artifact_fetch", errors.New("secret"), executor.Measurement{})
			if len(events) != 1 {
				t.Fatal("diagnostic rate limit bypass")
			}
		})
	}
}
func TestPreExecutionFailureIsDiagnosed(t *testing.T) {
	s, sc := service(t)
	var events []ExecutionFailure
	s.ObserveExecutionFailure = func(event ExecutionFailure) { events = append(events, event) }
	_, err := s.InvokeEndpoint(context.Background(), sc, "missing", abi.Request{})
	if err == nil || len(events) != 1 || events[0].Stage != "endpoint_lookup" {
		t.Fatal(err, events)
	}
}

func TestFailureScalarsPreserveAvailabilityAndBoundedFields(t *testing.T) {
	for _, available := range []bool{false, true} {
		t.Run(fmt.Sprint(available), func(t *testing.T) {
			s, _ := service(t)
			var event ExecutionFailure
			s.ObserveExecutionFailure = func(value ExecutionFailure) { event = value }
			m := executor.Measurement{
				PID: 42, Cause: "supervisor_deadline_or_cancel", ProtocolPhase: "artifact_response_wait", ArtifactMissConfirmed: true,
				AcquireNanos: 11, FrameWriteNanos: 22, ResponseReadNanos: 33, FrameWrite: executor.FrameTiming{Bytes: 44, EncodeNanos: 55, PipeWriteNanos: 66}, Exchanges: 2,
				CPUStatsAvailable: available, CPUUsageMicros: 77, CPUThrottledMicros: 88, ThrottledPeriods: 9,
				WorkerTimingsAvailable: available, WorkerCompileNanos: 100, WorkerInstantiateNanos: 200, WorkerGuestExecuteNanos: 300, WorkerCacheHit: true,
			}
			s.executionFailure("executor", context.DeadlineExceeded, m)
			if event.Stage != "executor_exchange" || event.ProtocolPhase != "artifact_response_wait" || !event.ArtifactMissConfirmed || event.AcquireNanos != 11 || event.FrameWriteNanos != 22 || event.ResponseReadNanos != 33 || event.FrameEncodedBytes != 44 || event.FrameEncodeNanos != 55 || event.PipeWriteNanos != 66 || event.Exchanges != 2 {
				t.Fatalf("timing fields lost: %+v", event)
			}
			if event.CPUStatsAvailable != available || event.CPUUsageMicros != 77 || event.CPUThrottledMicros != 88 || event.ThrottledPeriods != 9 {
				t.Fatalf("CPU fields lost: %+v", event)
			}
			if event.WorkerTimingsAvailable != available {
				t.Fatal("availability lost")
			}
			if available {
				if event.WorkerCompileNanos != 100 || event.WorkerInstantiateNanos != 200 || event.WorkerGuestExecuteNanos != 300 || !event.WorkerCacheHit {
					t.Fatal("worker timings lost")
				}
			} else if event.WorkerCompileNanos != 0 || event.WorkerInstantiateNanos != 0 || event.WorkerGuestExecuteNanos != 0 || event.WorkerCacheHit {
				t.Fatal("unavailable worker timings invented")
			}
			s.lastExecutionFailure.Store(0)
			m.ProtocolPhase = "secret guest-controlled text"
			s.executionFailure("executor", errors.New("secret"), m)
			encoded, _ := json.Marshal(event)
			if strings.Contains(string(encoded), "secret") || event.ProtocolPhase != "unknown" {
				t.Fatal("protocol phase was not allowlisted")
			}
		})
	}
}
