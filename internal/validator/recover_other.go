//go:build !linux

package validator

import "context"

func (p *Process) Recover(context.Context) error { return ErrUnavailable }
