package load

import (
	"context"
	"testing"
	"time"
)

func TestOpenLoopAccountsForEveryArrival(t *testing.T) {
	samples, e := Run(context.Background(), Config{Rate: 1000, Count: 50, Concurrency: 1, Timeout: time.Second, MaxLateness: time.Second}, func(ctx context.Context, _ int) Result {
		time.Sleep(10 * time.Millisecond)
		return Result{Outcome: "success"}
	})
	if e != nil {
		t.Fatal(e)
	}
	drops, success := 0, 0
	for i, s := range samples {
		if s.Index != i || s.Scheduled == 0 {
			t.Fatal(s)
		}
		if i > 0 && s.Scheduled-samples[i-1].Scheduled != int64(time.Millisecond) {
			t.Fatal("arrival clock depends on completion")
		}
		if s.Outcome == "generator_busy" {
			drops++
		} else if s.Outcome == "success" {
			success++
			if s.Actual == 0 || s.ScheduledLatency < s.Latency {
				t.Fatal(s)
			}
		} else {
			t.Fatal(s)
		}
	}
	if drops == 0 || success == 0 || drops+success != len(samples) {
		t.Fatal(drops, success)
	}
}
func TestCancelledArrivalsRemainVisible(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	samples, e := Run(ctx, Config{Rate: 1000, Count: 10, Concurrency: 1, Timeout: time.Second, MaxLateness: time.Second}, func(context.Context, int) Result { t.Error("called"); return Result{} })
	if e != nil {
		t.Fatal(e)
	}
	for _, s := range samples {
		if s.Outcome != "generator_cancelled" {
			t.Fatal(s)
		}
	}
}
