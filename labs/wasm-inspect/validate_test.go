package wasm

import (
	"context"
	"errors"
	"testing"
)

// single encodes one () -> i32 function, keeping mutation tests easy to read.
func single(code ...byte) []byte {
	b := []byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 5, 1, 0x60, 0, 1, 0x7f, 3, 2, 1, 0}
	b = append(b, 10, byte(len(code)+3), 1, byte(len(code)+1), 0)
	return append(b, code...)
}
func TestValidation(t *testing.T) {
	for _, tt := range []struct {
		name string
		code []byte
		want error
	}{
		{"constant", []byte{0x41, 1, 0x0b}, nil},
		{"missing result", []byte{0x0b}, ErrInvalid},
		{"extra result", []byte{0x41, 1, 0x41, 2, 0x0b}, ErrInvalid},
		{"local index", []byte{0x20, 0, 0x0b}, ErrInvalid},
		{"call index", []byte{0x10, 1, 0x0b}, ErrInvalid},
		{"underflow", []byte{0x6a, 0x0b}, ErrInvalid},
		{"unknown", []byte{0xff, 0x0b}, ErrUnsupported},
		{"i64", []byte{0x42, 0, 0x0b}, ErrUnsupported},
		{"missing end", []byte{0x41, 1}, ErrInvalid},
		{"extra end", []byte{0x41, 1, 0x0b, 0x0b}, ErrMalformed},
		{"branch depth", []byte{0x41, 1, 0x0d, 1, 0x0b}, ErrInvalid},
		{"branch missing value", []byte{0x41, 1, 0x0d, 0, 0x0b}, ErrInvalid},
		{"branch result", []byte{0x41, 42, 0x41, 1, 0x0d, 0, 0x0b}, nil},
		{"block result", []byte{2, 0x7f, 0x41, 42, 0x41, 1, 0x0d, 0, 0x0b, 0x0b}, nil},
		{"loop no label value", []byte{3, 0x7f, 0x41, 1, 0x0d, 0, 0x41, 42, 0x0b, 0x0b}, nil},
		{"block isolation", []byte{0x41, 1, 2, 0x40, 0x1a, 0x0b, 0x0b}, ErrInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(single(tt.code...))
			if !errors.Is(err, tt.want) {
				t.Fatalf("want %v got %v", tt.want, err)
			}
		})
	}
	if _, err := Parse(fixture(t, "add")); err != nil {
		t.Fatal(err)
	}
}
func FuzzParse(f *testing.F) {
	for _, name := range []string{"add", "control", "memory", "log"} {
		f.Add(fixture(f, name))
	}
	f.Add(single(0x41, 1, 0x0b))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > MaxModuleBytes {
			return
		}
		m, err := Parse(b)
		if err != nil {
			return
		}
		i, err := m.Instantiate(Host{Log: func(context.Context, []byte) error { return nil }})
		if err != nil {
			return
		}
		for n, e := range m.exports {
			if n >= 8 {
				break
			}
			if e.kind != 0 {
				continue
			}
			sig := m.types[m.functions[e.index].typeIndex]
			_, _ = i.Invoke(context.Background(), e.name, make([]uint32, sig.params), 256)
		}
	})
}
