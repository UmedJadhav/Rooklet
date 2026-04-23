//go:build !linux

package validator

import "context"

func (p *Process) run(context.Context, string, []byte) ([]byte, error) { return nil, ErrUnavailable }
