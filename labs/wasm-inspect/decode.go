// Package wasm is a bounded, deliberately incomplete teaching interpreter.
package wasm

import (
	"bytes"
	"fmt"
	"io"
)

const MaxModuleBytes = 1 << 20
const maxEntries = 4096
const maxLocals = 1024

type signature struct{ params, results int }
type function struct {
	imported                 bool
	importModule, importName string
	typeIndex                uint32
	locals                   int
	raw                      []byte
	code                     []instruction
}
type export struct {
	name  string
	kind  byte
	index uint32
}
type section struct {
	id           byte
	offset, size int
}

type memoryType struct{ min, max uint32 }
type segment struct {
	offset uint32
	data   []byte
}

// Module owns its decoded bytes and is immutable after Parse returns.
type Module struct {
	validated bool
	imports   int
	memory    *memoryType
	data      []segment
	types     []signature
	functions []function
	exports   []export
	sections  []section
}

// instruction will acquire decoded immediates during validation.
type instruction struct {
	op      byte
	arg     uint32
	end     int
	results int
}

// Decode checks the bounded binary envelope. Parse is
// the execution boundary; decoding alone does not prove stack correctness.
func Decode(data []byte) (*Module, error) {
	if len(data) > MaxModuleBytes {
		return nil, fmt.Errorf("%w: module exceeds 1 MiB", ErrLimit)
	}
	r := reader{data: data}
	if !bytes.Equal(r.take(8), []byte{0, 97, 115, 109, 1, 0, 0, 0}) {
		return nil, fmt.Errorf("%w: magic/version", ErrMalformed)
	}
	m := &Module{}
	var last byte
	var bodyCount uint32
	for r.pos < len(data) && r.err == nil {
		offset := r.pos
		id := r.byte()
		size := r.u32()
		payload := r.take(size)
		if r.err != nil {
			break
		}
		if len(m.sections) >= maxEntries {
			return nil, fmt.Errorf("%w: section count", ErrLimit)
		}
		m.sections = append(m.sections, section{id, offset, int(size)})
		if id == 0 {
			c := reader{data: payload}
			c.name()
			if c.err != nil {
				return nil, c.err
			}
			continue
		}
		if id > 11 {
			return nil, fmt.Errorf("%w: section %d", ErrUnsupported, id)
		}
		if id <= last {
			return nil, fmt.Errorf("%w: duplicate or out-of-order section %d", ErrMalformed, id)
		}
		last = id
		s := reader{data: payload}
		switch id {
		case 1:
			n := s.count(maxEntries)
			for j := uint32(0); j < n && s.err == nil; j++ {
				if s.byte() != 0x60 {
					s.fail(ErrUnsupported, "non-function type")
				}
				p := s.count(maxLocals)
				for k := uint32(0); k < p && s.err == nil; k++ {
					if s.byte() != 0x7f {
						s.fail(ErrUnsupported, "non-i32 parameter")
					}
				}
				q := s.u32()
				if q > 1 {
					s.fail(ErrUnsupported, "multi-value results")
				}
				for k := uint32(0); k < q && s.err == nil; k++ {
					if s.byte() != 0x7f {
						s.fail(ErrUnsupported, "non-i32 result")
					}
				}
				m.types = append(m.types, signature{int(p), int(q)})
			}
		case 2:
			n := s.count(1)
			for j := uint32(0); j < n && s.err == nil; j++ {
				mod, name := s.name(), s.name()
				if s.byte() != 0 {
					s.fail(ErrUnsupported, "non-function import")
				}
				m.functions = append(m.functions, function{imported: true, importModule: mod, importName: name, typeIndex: s.u32()})
				m.imports++
			}
		case 3:
			n := s.count(maxEntries)
			for j := uint32(0); j < n && s.err == nil; j++ {
				m.functions = append(m.functions, function{typeIndex: s.u32()})
			}
		case 5:
			n := s.count(1)
			if n == 1 {
				flags := s.byte()
				if flags > 1 {
					s.fail(ErrUnsupported, "memory limits flags")
				}
				min := s.u32()
				max := uint32(MaxMemoryPages)
				if flags == 1 {
					max = s.u32()
				}
				if min > max {
					s.fail(ErrInvalid, "memory minimum exceeds maximum")
				}
				if max > MaxMemoryPages {
					s.fail(ErrLimit, "memory pages")
				}
				m.memory = &memoryType{min, max}
			}
		case 7:
			n := s.count(maxEntries)
			names := map[string]bool{}
			for j := uint32(0); j < n && s.err == nil; j++ {
				e := export{name: s.name(), kind: s.byte(), index: s.u32()}
				if e.kind != 0 && e.kind != 2 {
					s.fail(ErrUnsupported, "export kind")
				}
				if names[e.name] {
					s.fail(ErrInvalid, "duplicate export name")
				}
				names[e.name] = true
				m.exports = append(m.exports, e)
			}
		case 10:
			bodyCount = s.count(maxEntries)
			if int(bodyCount) != len(m.functions)-m.imports {
				s.fail(ErrInvalid, "function/code count mismatch")
			}
			for j := uint32(0); j < bodyCount && s.err == nil; j++ {
				b := reader{data: s.take(s.u32())}
				groups := b.count(maxLocals)
				locals := uint32(0)
				for k := uint32(0); k < groups && b.err == nil; k++ {
					n := b.u32()
					if n > maxLocals-locals {
						b.fail(ErrLimit, "locals count")
						break
					}
					locals += n
					if b.byte() != 0x7f {
						b.fail(ErrUnsupported, "non-i32 local")
					}
				}
				if b.err != nil {
					return nil, b.err
				}
				m.functions[int(j)+m.imports].locals = int(locals)
				m.functions[int(j)+m.imports].raw = append([]byte(nil), b.data[b.pos:]...)
			}
		case 11:
			n := s.count(maxEntries)
			for j := uint32(0); j < n && s.err == nil; j++ {
				if s.u32() != 0 {
					s.fail(ErrUnsupported, "only active data for memory zero")
				}
				if s.byte() != 0x41 {
					s.fail(ErrUnsupported, "data offset expression")
				}
				offset := uint32(s.i32())
				if s.byte() != 0x0b {
					s.fail(ErrMalformed, "data expression end")
				}
				b := s.take(s.u32())
				m.data = append(m.data, segment{offset, append([]byte(nil), b...)})
			}
		default:
			return nil, fmt.Errorf("%w: section %d", ErrUnsupported, id)
		}
		if err := s.done(); err != nil {
			return nil, fmt.Errorf("section %d: %w", id, err)
		}
	}
	if err := r.done(); err != nil {
		return nil, err
	}
	if int(bodyCount) != len(m.functions)-m.imports {
		return nil, fmt.Errorf("%w: missing code section", ErrInvalid)
	}
	for _, f := range m.functions {
		if uint64(f.typeIndex) >= uint64(len(m.types)) {
			return nil, fmt.Errorf("%w: type index", ErrInvalid)
		}
	}
	for _, e := range m.exports {
		if (e.kind == 0 && uint64(e.index) >= uint64(len(m.functions))) || (e.kind == 2 && (e.index != 0 || m.memory == nil)) {
			return nil, fmt.Errorf("%w: function export index", ErrInvalid)
		}
	}
	if len(m.data) > 0 && m.memory == nil {
		return nil, fmt.Errorf("%w: data without memory", ErrInvalid)
	}
	return m, nil
}

// Inspect displays section locations and the separate function/type namespaces.
func (m *Module) Inspect(w io.Writer) error {
	for _, s := range m.sections {
		if _, err := fmt.Fprintf(w, "section %d offset=0x%x payload=%d\n", s.id, s.offset, s.size); err != nil {
			return err
		}
	}
	for _, e := range m.exports {
		if e.kind == 2 {
			if _, err := fmt.Fprintf(w, "export %q memory=%d pages=%d..%d\n", e.name, e.index, m.memory.min, m.memory.max); err != nil {
				return err
			}
			continue
		}
		f := m.functions[e.index]
		t := m.types[f.typeIndex]
		if _, err := fmt.Fprintf(w, "export %q func=%d type=%d (i32 x %d) -> (i32 x %d)\n", e.name, e.index, f.typeIndex, t.params, t.results); err != nil {
			return err
		}
	}
	return nil
}
