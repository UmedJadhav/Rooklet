//go:build !linux || (!arm64 && !amd64)

package sandbox

import "errors"

func Harden() error { return errors.New("hardened helpers require Linux arm64 or amd64") }
