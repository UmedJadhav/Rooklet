// Package placement filters hard constraints before comparing bounded worker sets.
package placement

import (
	"errors"
	"time"
)

type Policy string

const (
	RoundRobin    Policy = "round-robin"
	LeastLoaded   Policy = "least-loaded"
	CapacityAware Policy = "capacity-aware"
)

var ErrUnavailable = errors.New("no eligible worker")

type Candidate struct {
	ID, Region, Runtime            string
	Tenant                         string // static single-tenant worker profile; never caller-supplied authorization
	Epoch                          uint64
	HealthyUntil                   time.Time
	Draining                       bool
	Active, Slots                  int
	MemoryAvailable, MemoryPerSlot int64
}
type Request struct {
	Tenant, Region, Runtime string
	MemoryBytes             int64
}

// Choose returns an index into candidates. Ties follow the rotating cursor.
// Active includes gateway reservations; heartbeats alone lag behind dispatch.
// Memory is a conservative configured reservation, not an RSS attribution.
func Choose(policy Policy, candidates []Candidate, request Request, now time.Time, cursor uint64) (int, error) {
	if policy != RoundRobin && policy != LeastLoaded && policy != CapacityAware {
		return -1, errors.New("invalid placement policy")
	}
	if len(candidates) == 0 || len(candidates) > 64 || request.Tenant == "" || request.Region == "" || request.Runtime == "" || request.MemoryBytes <= 0 {
		return -1, ErrUnavailable
	}
	best := -1
	bestLoad, bestSlots := 0, 1
	for offset := 0; offset < len(candidates); offset++ {
		index := (int(cursor%uint64(len(candidates))) + offset) % len(candidates)
		c := candidates[index]
		if c.Epoch == 0 || !now.Before(c.HealthyUntil) || c.Draining || c.Region != request.Region || c.Runtime != request.Runtime || c.Tenant != request.Tenant || c.Active < 0 || c.Slots <= c.Active || c.Slots > 128 || c.MemoryPerSlot <= 0 || c.MemoryAvailable < max(request.MemoryBytes, c.MemoryPerSlot) {
			continue
		}
		slots := c.Slots
		if policy == CapacityAware {
			// Clamp in int64 before conversion/addition: memory can be MaxInt64,
			// while usable slots are bounded to 128 on every architecture.
			memorySlots := min(int64(c.Slots-c.Active), c.MemoryAvailable/max(request.MemoryBytes, c.MemoryPerSlot))
			slots = c.Active + int(memorySlots)
			if slots <= c.Active {
				continue
			}
		}
		if best < 0 || policy == LeastLoaded && c.Active < bestLoad || policy == CapacityAware && c.Active*bestSlots < bestLoad*slots {
			best, bestLoad, bestSlots = index, c.Active, slots
		}
		if policy == RoundRobin {
			break
		}
	}
	if best < 0 {
		return -1, ErrUnavailable
	}
	return best, nil
}
