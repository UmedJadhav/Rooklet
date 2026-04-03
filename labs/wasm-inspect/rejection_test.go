package wasm

import (
	"encoding/binary"
	"errors"
	"testing"
)

func binaryModule(sections ...[]byte) []byte {
	b := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	for _, s := range sections {
		b = append(b, s[0])
		b = binary.AppendUvarint(b, uint64(len(s)-1))
		b = append(b, s[1:]...)
	}
	return b
}
func TestRejectStructure(t *testing.T) {
	for _, tt := range []struct {
		name  string
		parts [][]byte
		want  error
	}{
		{"bad type index", [][]byte{{3, 1, 0}, {10, 1, 2, 0, 0x0b}}, ErrInvalid},
		{"non-i32 type", [][]byte{{1, 1, 0x60, 1, 0x7e, 0}}, ErrUnsupported},
		{"multi result", [][]byte{{1, 1, 0x60, 0, 2, 0x7f, 0x7f}}, ErrUnsupported},
		{"memory min max", [][]byte{{5, 1, 1, 2, 1}}, ErrInvalid},
		{"shared memory", [][]byte{{5, 1, 3, 1, 1}}, ErrUnsupported},
		{"memory limit", [][]byte{{5, 1, 1, 1, 17}}, ErrLimit},
		{"bad export kind", [][]byte{{7, 1, 1, 'x', 1, 0}}, ErrUnsupported},
		{"bad memory export", [][]byte{{7, 1, 1, 'x', 2, 0}}, ErrInvalid},
		{"bad import signature", [][]byte{{1, 1, 0x60, 0, 0}, {2, 1, 3, 'e', 'n', 'v', 3, 'l', 'o', 'g', 0, 0}}, ErrInvalid},
		{"memory import", [][]byte{{2, 1, 3, 'e', 'n', 'v', 1, 'm', 2, 0, 1}}, ErrUnsupported},
		{"data no memory", [][]byte{{11, 1, 0, 0x41, 0, 0x0b, 0}}, ErrInvalid},
		{"passive data", [][]byte{{11, 1, 1, 0}}, ErrUnsupported},
		{"data wrong expr", [][]byte{{11, 1, 0, 0x23, 0, 0x0b, 0}}, ErrUnsupported},
		{"data expr end", [][]byte{{11, 1, 0, 0x41, 0, 0x00, 0}}, ErrMalformed},
		{"bad UTF8", [][]byte{{7, 1, 1, 0xff, 0, 0}}, ErrMalformed},
		{"duplicate exports", [][]byte{{5, 1, 0, 1}, {7, 2, 1, 'x', 2, 0, 1, 'x', 2, 0}}, ErrInvalid},
		{"start unsupported", [][]byte{{8, 0}}, ErrUnsupported},
		{"global unsupported", [][]byte{{6, 0}}, ErrUnsupported},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Parse(binaryModule(tt.parts...)); !errors.Is(err, tt.want) {
				t.Fatalf("want %v got %v", tt.want, err)
			}
		})
	}
	for _, code := range [][]byte{{0x41, 0, 0x28, 2, 0, 0x0b}, {0x3f, 0, 0x0b}, {0x41, 0, 0x40, 0, 0x0b}} {
		if _, err := Parse(single(code...)); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
}
func TestDataInitializationTrap(t *testing.T) {
	for _, offset := range [][]byte{{0x7f}, {0x80, 0x80, 4}} {
		data := append([]byte{11, 1, 0, 0x41}, offset...)
		data = append(data, 0x0b, 1, 'x')
		m, err := Parse(binaryModule([]byte{5, 1, 0, 1}, data))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = m.Instantiate(Host{}); !errors.Is(err, ErrTrap) {
			t.Fatal(err)
		}
	}
}
func TestMemoryInstructionValidation(t *testing.T) {
	prefix := [][]byte{{1, 1, 0x60, 0, 1, 0x7f}, {3, 1, 0}, {5, 1, 0, 1}}
	for _, code := range [][]byte{{0x41, 0, 0x28, 3, 0, 0x0b}, {0x3f, 1, 0x0b}} {
		body := append([]byte{10, 1, byte(len(code) + 1), 0}, code...)
		_, err := Parse(binaryModule(append(prefix, body)...))
		if err == nil {
			t.Fatal("bad alignment/reserved accepted")
		}
	}
}
func TestBoundsAndOwnership(t *testing.T) {
	if _, err := Parse(make([]byte, MaxModuleBytes+1)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	b := fixture(t, "add")
	m, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	for j := range b {
		b[j] = 0
	}
	if _, err = m.Instantiate(Host{}); err != nil {
		t.Fatal(err)
	}
	// Repeated custom sections are legal and do not affect standard ordering.
	if _, err = Parse(binaryModule([]byte{0, 0}, []byte{1, 0}, []byte{0, 0}, []byte{0, 0})); err != nil {
		t.Fatal(err)
	}
}
