// schedulerbench compares actual bounded actor dispatch under synthetic service
// times. It is not an end-to-end Wasm or regional performance measurement.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"rooklet.local/rooklet/internal/actor"
	"rooklet.local/rooklet/internal/load"
	"rooklet.local/rooklet/internal/placement"
	"sync"
	"time"
)

type Trial struct {
	Policy  placement.Policy
	Trial   int
	Samples []load.Sample
}

func main() {
	output := flag.String("out", "scheduler.json", "raw output")
	flag.Parse()
	var trials []Trial
	for _, policy := range []placement.Policy{placement.RoundRobin, placement.LeastLoaded, placement.CapacityAware} {
		for trial := 0; trial < 5; trial++ {
			system, e := actor.New(actor.Config{MaxActors: 7, MaxWaiters: 32, EventCapacity: 16})
			must(e)
			var pids [][]actor.PID
			candidates := make([]placement.Candidate, 3)
			busy := make([][]bool, 3)
			for worker, slots := range []int{1, 4, 2} {
				candidates[worker] = placement.Candidate{Tenant: "t", Region: "local", Runtime: "v1", Epoch: 1, HealthyUntil: time.Now().Add(time.Hour), Slots: slots, MemoryPerSlot: 1, MemoryAvailable: int64(slots)}
				pids = append(pids, nil)
				busy[worker] = make([]bool, slots)
				for range slots {
					pid, e := system.Spawn(func() actor.Behavior {
						return actor.ReceiveFunc(func(context.Context, any) (any, error) { time.Sleep(5 * time.Millisecond); return nil, nil })
					}, actor.Options{Mailbox: 1})
					must(e)
					pids[worker] = append(pids[worker], pid)
				}
			}
			var mu sync.Mutex
			var cursor uint64
			samples, e := load.Run(context.Background(), load.Config{Rate: 1500, Count: 750, Concurrency: 32, Timeout: time.Second, MaxLateness: 2 * time.Millisecond}, func(ctx context.Context, _ int) load.Result {
				begin := time.Now()
				mu.Lock()
				index, e := placement.Choose(policy, candidates, placement.Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: 1}, time.Now(), cursor)
				if e != nil {
					mu.Unlock()
					return load.Result{Outcome: "rejected"}
				}
				cursor = uint64(index + 1)
				slot := 0
				for busy[index][slot] {
					slot++
				}
				busy[index][slot] = true
				candidates[index].Active++
				candidates[index].MemoryAvailable--
				mu.Unlock()
				choice := time.Since(begin).Nanoseconds()
				_, e = system.Ask(ctx, pids[index][slot], nil)
				mu.Lock()
				busy[index][slot] = false
				candidates[index].Active--
				candidates[index].MemoryAvailable++
				mu.Unlock()
				result := load.Result{Outcome: "success", Detail: map[string]any{"worker": index, "placement_ns": choice}}
				if e != nil {
					result.Outcome = "error"
				}
				return result
			})
			must(e)
			must(system.Shutdown(context.Background()))
			trials = append(trials, Trial{policy, trial, samples})
		}
	}
	data, e := json.Marshal(trials)
	must(e)
	must(os.WriteFile(*output, data, 0644))
}
func must(e error) {
	if e != nil {
		panic(e)
	}
}
