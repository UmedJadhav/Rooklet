package wasm

import (
	"context"
	"errors"
	"testing"
)

func instance(t testing.TB, name string) *Instance {
	t.Helper()
	m, e := Parse(fixture(t, name))
	if e != nil {
		t.Fatal(e)
	}
	i, e := m.Instantiate(Host{})
	if e != nil {
		t.Fatal(e)
	}
	return i
}
func TestRun(t *testing.T) {
	i := instance(t, "control")
	for _, tt := range []struct {
		name string
		args []uint32
		want uint32
	}{
		{"call", []uint32{41}, 42}, {"call", []uint32{0xffffffff}, 0}, {"countdown", []uint32{50}, 0},
		{"block_value", nil, 42}, {"fallthrough", []uint32{0}, 43}, {"fallthrough", []uint32{1}, 42}, {"nested", nil, 42}, {"loop_value", []uint32{3}, 99}, {"function_branch", nil, 42},
		{"signed", []uint32{0xffffffff, 1}, 1}, {"unsigned", []uint32{0xffffffff, 1}, 0},
	} {
		got, err := i.Invoke(context.Background(), tt.name, tt.args, 10000)
		if err != nil || len(got) != 1 || got[0] != tt.want {
			t.Fatalf("%s: %v %v", tt.name, got, err)
		}
	}
	for _, tt := range []struct {
		name string
		want error
	}{{"infinite", ErrBudget}, {"recurse", ErrLimit}, {"absent", ErrLink}} {
		_, err := i.Invoke(context.Background(), tt.name, nil, 1000)
		if !errors.Is(err, tt.want) {
			t.Fatalf("%s: %v", tt.name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := i.Invoke(ctx, "infinite", nil, 100); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	add := instance(t, "add")
	got, err := add.Invoke(context.Background(), "add", []uint32{20, 22}, 4)
	if err != nil || got[0] != 42 {
		t.Fatal(got, err)
	}
	if _, err = add.Invoke(context.Background(), "add", []uint32{20, 22}, 3); !errors.Is(err, ErrBudget) {
		t.Fatal(err)
	}
	if _, err = add.Invoke(context.Background(), "add", nil, 10); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
