package executor

import "time"

// Provisional ADR0014 policy, not a latency SLO. Caller deadlines always win.
const (
	InvocationLimit  = 10 * time.Second
	PreparationLimit = 8 * time.Second
	WarmLimit        = 5 * time.Second
	GuestLimit       = time.Second
	CleanupLimit     = 4 * time.Second
)

func (c Config) phaseLimits() (preparation, warm time.Duration, compilers int, err error) {
	if c.Timeout <= 0 || c.Timeout > InvocationLimit || c.PreparationTimeout < 0 || c.PreparationTimeout > PreparationLimit || c.WarmTimeout < 0 || c.WarmTimeout > WarmLimit || c.MaxCompilers < 0 || c.MaxCompilers > c.MaxSlots {
		return 0, 0, 0, ErrFailed
	}
	preparation, warm, compilers = c.PreparationTimeout, c.WarmTimeout, c.MaxCompilers
	// Zero optional fields preserve the existing single timeout cap.
	if preparation == 0 {
		preparation = c.Timeout
	}
	if warm == 0 {
		warm = c.Timeout
	}
	if compilers == 0 {
		compilers = c.MaxSlots
	}
	if compilers < 1 {
		return 0, 0, 0, ErrFailed
	}
	return min(preparation, c.Timeout), min(warm, c.Timeout), compilers, nil
}
