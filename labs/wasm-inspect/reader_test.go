package wasm

import (
	"errors"
	"os"
	"testing"
)

func TestLEB(t *testing.T) {
	for _, tt := range []struct {
		b      []byte
		want   uint32
		signed bool
		bad    bool
	}{
		{[]byte{0}, 0, false, false}, {[]byte{0x80, 0}, 0, false, false}, {[]byte{0xff, 0xff, 0xff, 0xff, 0x0f}, 0xffffffff, false, false},
		{[]byte{0xff, 0xff, 0xff, 0xff, 0x10}, 0, false, true}, {[]byte{0x80}, 0, false, true}, {[]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0}, 0, false, true},
		{[]byte{0x7f}, 0xffffffff, true, false}, {[]byte{0xff, 0x7f}, 0xffffffff, true, false}, {[]byte{0x80, 0x80, 0x80, 0x80, 0x78}, 0x80000000, true, false},
		{[]byte{0xff, 0xff, 0xff, 0xff, 0x07}, 0x7fffffff, true, false}, {[]byte{0x80, 0x80, 0x80, 0x80, 0x08}, 0, true, true}, {[]byte{0x80, 0x80, 0x80, 0x80, 0x77}, 0, true, true},
		{[]byte{0x80}, 0, true, true}, {[]byte{0x80, 0x80, 0x80, 0x80, 0x80}, 0, true, true},
	} {
		r := reader{data: tt.b}
		var got uint32
		if tt.signed {
			got = uint32(r.i32())
		} else {
			got = r.u32()
		}
		if (r.err != nil) != tt.bad || (!tt.bad && got != tt.want) {
			t.Fatalf("%x signed=%v: got %x, %v", tt.b, tt.signed, got, r.err)
		}
	}
}
func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, e := os.ReadFile("testdata/" + name + ".wasm")
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestDecode(t *testing.T) {
	b := fixture(t, "add")
	m, e := Decode(b)
	if e != nil {
		t.Fatal(e)
	}
	if len(m.functions) != 1 || m.exports[0].name != "add" {
		t.Fatal(m)
	}
	for n := 0; n < len(b); n++ {
		if n == 8 || n == 17 {
			continue
		}
		if _, err := Decode(b[:n]); err == nil {
			t.Errorf("truncated at %d accepted", n)
		}
	}
	for _, tail := range [][]byte{{1, 0}, {12, 0}, {0, 1, 0xff}, {10, 0}, {0, 0}, {0, 0xff, 0xff, 0xff, 0xff, 0x0f}} {
		if _, err := Decode(append(append([]byte{}, b...), tail...)); err == nil {
			t.Errorf("tail %x accepted", tail)
		}
	}
	if _, err := Decode(append(b, 4, 0)); !errors.Is(err, ErrMalformed) {
		t.Fatal(err)
	}
}

func TestMaximumIndices(t *testing.T) {
	for _, body := range [][]byte{
		{1, 5, 1, 0x60, 0, 1, 0x7f, 3, 6, 1, 0xff, 0xff, 0xff, 0xff, 0x0f, 10, 6, 1, 4, 0, 0x41, 0, 0x0b},
		{7, 9, 1, 1, 'f', 0, 0xff, 0xff, 0xff, 0xff, 0x0f},
	} {
		b := append([]byte{0, 97, 115, 109, 1, 0, 0, 0}, body...)
		if _, err := Decode(b); !errors.Is(err, ErrInvalid) {
			t.Fatalf("max index: %v", err)
		}
	}
}
