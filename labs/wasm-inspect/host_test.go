package wasm

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestHost(t *testing.T) {
	m, e := Parse(fixture(t, "log"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Instantiate(Host{}); !errors.Is(e, ErrLink) {
		t.Fatal(e)
	}
	var retained [][]byte
	i, e := m.Instantiate(Host{Log: func(ctx context.Context, b []byte) error { retained = append(retained, b); return ctx.Err() }})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if _, e = i.Invoke(ctx, "run", nil, 100); e != nil {
		t.Fatal(e)
	}
	if string(retained[0]) != "hello" {
		t.Fatal("retained host bytes changed with guest memory")
	}
	retained[0][0] = 'x'
	guest, e := i.ReadMemory(0, 1)
	if e != nil || guest[0] != 0 {
		t.Fatal("host can mutate guest")
	}
	for _, tt := range []struct {
		ptr, n uint32
		want   error
	}{{65535, 2, ErrTrap}, {0xffffffff, 1, ErrTrap}, {0, 4097, ErrLimit}} {
		_, e = i.Invoke(ctx, "log", []uint32{tt.ptr, tt.n}, 10)
		if !errors.Is(e, tt.want) {
			t.Fatal(e)
		}
	}
	if _, e = i.Invoke(ctx, "log", []uint32{65536, 0}, 10); e != nil {
		t.Fatal(e)
	}
	if _, e = i.Invoke(ctx, "flood", nil, 1000); !errors.Is(e, ErrLimit) {
		t.Fatal(e)
	}
	wrong := bytes.Replace(fixture(t, "log"), []byte("env"), []byte("bad"), 1)
	other, e := Parse(wrong)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = other.Instantiate(Host{Log: func(context.Context, []byte) error { return nil }}); !errors.Is(e, ErrLink) {
		t.Fatal(e)
	}
	hostFailure := errors.New("sink unavailable")
	i, e = m.Instantiate(Host{Log: func(context.Context, []byte) error { return hostFailure }})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = i.Invoke(ctx, "run", nil, 100); !errors.Is(e, hostFailure) {
		t.Fatal(e)
	}
	raw, e := Decode(fixture(t, "log"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = raw.Instantiate(Host{}); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
}
