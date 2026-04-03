package wasm

import (
	"context"
	"errors"
	"testing"
)

func TestMemory(t *testing.T) {
	i := instance(t, "memory")
	ctx := context.Background()
	invoke := func(name string, args ...uint32) []uint32 {
		t.Helper()
		v, e := i.Invoke(ctx, name, args, 100)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	if v := invoke("load", 0)[0]; v != 0x44434241 {
		t.Fatalf("data/endian: %x", v)
	}
	invoke("store", 65532, 0x12345678)
	if invoke("load", 65532)[0] != 0x12345678 {
		t.Fatal("last word")
	}
	invoke("store", 1, 0xaabbccdd)
	if invoke("load", 1)[0] != 0xaabbccdd {
		t.Fatal("unaligned")
	}
	for _, tt := range []struct {
		name string
		addr uint32
	}{{"load", 65533}, {"load", 0xffffffff}, {"offset", 0xfffffffc}, {"offset", 0xffffffff}} {
		if _, e := i.Invoke(ctx, tt.name, []uint32{tt.addr}, 100); !errors.Is(e, ErrTrap) {
			t.Fatal(tt, e)
		}
	}
	if invoke("grow", 0)[0] != 1 || invoke("grow", 1)[0] != 1 || invoke("size")[0] != 2 {
		t.Fatal("growth")
	}
	if invoke("load", 65536)[0] != 0 {
		t.Fatal("growth is not zero-filled")
	}
	if invoke("grow", 1)[0] != 0xffffffff || invoke("grow", 0xffffffff)[0] != 0xffffffff || invoke("size")[0] != 2 {
		t.Fatal("failed growth changed memory")
	}
	b, e := i.ReadMemory(0, 4)
	if e != nil {
		t.Fatal(e)
	}
	b[0] = 0
	if invoke("load", 0)[0]&255 != 65 {
		t.Fatal("host alias")
	}
	if _, e = i.ReadMemory(0xffffffff, 2); !errors.Is(e, ErrTrap) {
		t.Fatal(e)
	}
	j := instance(t, "memory")
	v, e := j.Invoke(ctx, "load", []uint32{0}, 100)
	if e != nil || v[0] != 0x44434241 {
		t.Fatal("instance isolation", v, e)
	}
}
