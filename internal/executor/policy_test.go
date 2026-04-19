package executor

import (
	"testing"
	"time"
)

func TestPhaseLimitsCompatibilityAndClamping(t *testing.T) {
	for _, timeout := range []time.Duration{time.Millisecond, InvocationLimit} {
		p, w, n, err := (Config{Timeout: timeout, MaxSlots: 2}).phaseLimits()
		if err != nil || p != timeout || w != timeout || n != 2 {
			t.Fatal(p, w, n, err)
		}
	}
	p, w, n, err := (Config{Timeout: time.Second, PreparationTimeout: PreparationLimit, WarmTimeout: WarmLimit, MaxSlots: 4, MaxCompilers: 2}).phaseLimits()
	if err != nil || p != time.Second || w != time.Second || n != 2 {
		t.Fatal(p, w, n, err)
	}
	for _, c := range []Config{
		{Timeout: -1, MaxSlots: 1}, {Timeout: InvocationLimit + 1, MaxSlots: 1},
		{Timeout: time.Second, PreparationTimeout: -1, MaxSlots: 1},
		{Timeout: time.Second, PreparationTimeout: PreparationLimit + 1, MaxSlots: 1},
		{Timeout: time.Second, WarmTimeout: WarmLimit + 1, MaxSlots: 1},
		{Timeout: time.Second, MaxCompilers: 2, MaxSlots: 1},
	} {
		if _, _, _, err := c.phaseLimits(); err == nil {
			t.Fatal("invalid policy accepted", c)
		}
	}
}
