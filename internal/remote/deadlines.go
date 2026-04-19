package remote

import (
	"time"

	"rooklet.local/rooklet/internal/executor"
)

const (
	ExecutionClientTimeout = executor.InvocationLimit + time.Second
	ExecutionServerTimeout = executor.InvocationLimit + executor.CleanupLimit + time.Second
	HeartbeatFreshness     = 5 * time.Second
	ReservationCleanup     = executor.CleanupLimit + ClockSkew
)

// Wire1's computed-budget validation stays at 30s for old peers. Local execution
// is always bounded by the tighter policy, caller, remaining and exact lease.
func executionBudget(in Execute, now time.Time) (time.Duration, error) {
	if in.Remaining <= int64(ClockSkew) || in.Deadline <= now.Add(ClockSkew).UnixNano() || in.Lease.Expires <= now.Add(ClockSkew).UnixNano() {
		return 0, ErrProtocol
	}
	budget := min(time.Duration(in.Remaining)-ClockSkew, time.Unix(0, in.Deadline).Sub(now)-ClockSkew)
	lease := time.Unix(0, in.Lease.Expires).Sub(now) - ClockSkew
	if budget <= 0 || budget > 30*time.Second || lease <= 0 {
		return 0, ErrProtocol
	}
	return min(budget, lease, executor.InvocationLimit), nil
}
