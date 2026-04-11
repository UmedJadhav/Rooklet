// Package load produces bounded open-loop arrivals independently of completions.
package load

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

type Config struct {
	Rate               float64
	Count, Concurrency int
	Timeout            time.Duration
	MaxLateness        time.Duration
}
type Result struct {
	Outcome string `json:"outcome"`
	Status  int    `json:"status"`
	Bytes   int64  `json:"response_bytes"`
	Detail  any    `json:"detail,omitempty"`
}
type Sample struct {
	Index            int   `json:"index"`
	Scheduled        int64 `json:"scheduled_unix_ns"`
	Actual           int64 `json:"actual_unix_ns"`
	End              int64 `json:"end_unix_ns"`
	Lag              int64 `json:"send_lag_ns"`
	Latency          int64 `json:"latency_ns"`
	ScheduledLatency int64 `json:"scheduled_latency_ns"`
	Result
}
type Call func(context.Context, int) Result

func Run(ctx context.Context, c Config, call Call) ([]Sample, error) {
	if math.IsNaN(c.Rate) || math.IsInf(c.Rate, 0) || c.Rate <= 0 || c.Rate > 100000 || c.Count < 1 || c.Count > 100000 || c.Concurrency < 1 || c.Concurrency > 256 || c.Timeout <= 0 || c.MaxLateness <= 0 || call == nil {
		return nil, errors.New("invalid load limits")
	}
	samples := make([]Sample, c.Count)
	jobs := make(chan int)
	var workers sync.WaitGroup
	start := time.Now().Add(10 * time.Millisecond)
	for range c.Concurrency {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				scheduled := start.Add(time.Duration(float64(i) * float64(time.Second) / c.Rate))
				actual := time.Now()
				callCtx, cancel := context.WithTimeout(ctx, c.Timeout)
				result := call(callCtx, i)
				cancel()
				end := time.Now()
				samples[i] = Sample{Index: i, Scheduled: scheduled.UnixNano(), Actual: actual.UnixNano(), End: end.UnixNano(), Lag: int64(actual.Sub(scheduled)), Latency: int64(end.Sub(actual)), ScheduledLatency: int64(end.Sub(scheduled)), Result: result}
			}
		}()
	}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for i := 0; i < c.Count; i++ {
		scheduled := start.Add(time.Duration(float64(i) * float64(time.Second) / c.Rate))
		if delay := time.Until(scheduled); delay > 0 {
			timer.Reset(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
		}
		now := time.Now()
		s := Sample{Index: i, Scheduled: scheduled.UnixNano(), End: now.UnixNano(), Lag: int64(now.Sub(scheduled))}
		if ctx.Err() != nil {
			s.Outcome = "generator_cancelled"
			samples[i] = s
			continue
		}
		if now.Sub(scheduled) > c.MaxLateness {
			s.Outcome = "generator_late"
			samples[i] = s
			continue
		}
		select {
		case jobs <- i:
		default:
			s.Outcome = "generator_busy"
			samples[i] = s
		}
	}
	close(jobs)
	workers.Wait()
	// Observe the entire offered-load window, even if the final call finishes
	// before its last inter-arrival interval. Drain time can extend this window.
	if delay := time.Until(start.Add(time.Duration(float64(c.Count) * float64(time.Second) / c.Rate))); delay > 0 {
		timer.Reset(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return samples, nil
}
