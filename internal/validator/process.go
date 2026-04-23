// Package validator runs hostile compilation in a disposable Linux cgroup.
// Cgroups bound resources; they are not a complete malicious-native-code sandbox.
package validator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var ErrUnavailable = errors.New("validator_unavailable")
var ErrRejected = errors.New("artifact_invalid")
var ErrBudget = errors.New("validator_budget_exceeded")

// Termination is bounded kernel/supervisor evidence, captured before scope removal.
type Termination struct {
	Cause                string
	OOMKills, MemoryPeak int64
}

func (e *Termination) Error() string {
	return fmt.Sprintf("%s: cause=%s oom_kills=%d peak=%d", ErrBudget, e.Cause, e.OOMKills, e.MemoryPeak)
}
func (e *Termination) Unwrap() error { return ErrBudget }

type Process struct {
	Binary, CgroupRoot string
	MemoryBytes        int64
	Timeout            time.Duration
	slots              chan struct{}
	mu                 sync.Mutex
	closing, poisoned  bool
	active             int
	drained            chan struct{}
}

func New(binary, root string, memory int64, timeout time.Duration) (*Process, error) {
	if binary == "" || root == "" || memory < 16<<20 || memory > 1<<30 || timeout <= 0 || timeout > 30*time.Second {
		return nil, ErrUnavailable
	}
	return &Process{Binary: binary, CgroupRoot: root, MemoryBytes: memory, Timeout: timeout, slots: make(chan struct{}, 2), drained: make(chan struct{})}, nil
}
func (p *Process) Validate(ctx context.Context, data []byte) error {
	_, err := p.Run(ctx, "validate", data)
	return err
}
func (p *Process) Run(ctx context.Context, mode string, input []byte) ([]byte, error) {
	if mode != "validate" && mode != "preview" {
		return nil, ErrUnavailable
	}
	if len(input) > 16<<20 {
		return nil, ErrRejected
	}
	p.mu.Lock()
	if p.closing || p.poisoned {
		p.mu.Unlock()
		return nil, ErrUnavailable
	}
	select {
	case p.slots <- struct{}{}:
		p.active++
	default:
		p.mu.Unlock()
		return nil, ErrUnavailable
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		<-p.slots
		p.active--
		if p.closing && p.active == 0 {
			close(p.drained)
		}
	}()
	return p.run(ctx, mode, input)
}

func (p *Process) quarantine() { p.mu.Lock(); p.poisoned = true; p.mu.Unlock() }
func (p *Process) Close(ctx context.Context) error {
	p.mu.Lock()
	if !p.closing {
		p.closing = true
		if p.active == 0 {
			close(p.drained)
		}
	}
	p.mu.Unlock()
	select {
	case <-p.drained:
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.poisoned {
			return ErrUnavailable
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
