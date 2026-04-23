//go:build !linux

package main

import "errors"

func harden() error { return errors.New("Linux isolation required") }
