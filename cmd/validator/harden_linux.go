//go:build linux

package main

import "rooklet.local/rooklet/internal/sandbox"

func harden() error { return sandbox.Harden() }
