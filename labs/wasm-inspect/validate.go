package wasm

import "fmt"

const maxStack = 4096
const maxLabels = 128

type controlType struct {
	op                     byte
	height, results, start int
}

// Parse decodes and validates every body, including unexported functions.
func Parse(data []byte) (*Module, error) {
	m, err := Decode(data)
	if err != nil {
		return nil, err
	}
	for i := range m.functions {
		f := m.functions[i]
		if f.imported {
			t := m.types[f.typeIndex]
			if t.params != 2 || t.results != 0 {
				return nil, fmt.Errorf("%w: host import must be (i32,i32)->()", ErrInvalid)
			}
			continue
		}
		if err = m.validate(i); err != nil {
			return nil, fmt.Errorf("function %d: %w", i, err)
		}
	}
	m.validated = true
	return m, nil
}

func (m *Module) validate(index int) error {
	f := &m.functions[index]
	sig := m.types[f.typeIndex]
	if f.locals+sig.params > maxLocals {
		return fmt.Errorf("%w: parameters plus locals", ErrLimit)
	}
	r := reader{data: f.raw}
	height := 0
	controls := []controlType{{op: 0xff, results: sig.results, start: -1}}
	// Every admitted value is i32, so the type stack can be represented by its
	// height. Non-i32 signatures, locals, and instructions are rejected at decode.
	pop := func(n int) {
		if height-n < controls[len(controls)-1].height {
			r.fail(ErrInvalid, "operand stack underflow across block boundary")
		} else {
			height -= n
		}
	}
	for r.pos < len(r.data) && r.err == nil {
		in := instruction{op: r.byte(), end: -1}
		switch in.op {
		case 0x02, 0x03: // block/loop with no parameters and zero or one result
			b := r.byte()
			switch b {
			case 0x40:
			case 0x7f:
				in.results = 1
			default:
				r.fail(ErrUnsupported, "block type")
			}
			if len(controls) >= maxLabels {
				r.fail(ErrLimit, "control nesting")
				break
			}
			controls = append(controls, controlType{in.op, height, in.results, len(f.code)})
		case 0x0b:
			c := controls[len(controls)-1]
			if height != c.height+c.results {
				r.fail(ErrInvalid, "end stack does not match result arity")
			}
			controls = controls[:len(controls)-1]
			if c.start >= 0 {
				f.code[c.start].end = len(f.code)
			}
			if len(controls) == 0 {
				f.code = append(f.code, in)
				return r.done()
			}
		case 0x0d: // br_if consumes condition, retains label arguments on fallthrough
			in.arg = r.u32()
			pop(1)
			if uint64(in.arg) >= uint64(len(controls)) {
				r.fail(ErrInvalid, "branch depth")
				break
			}
			target := controls[len(controls)-1-int(in.arg)]
			arity := target.results
			if target.op == 0x03 {
				arity = 0
			}
			pop(arity)
			height += arity
		case 0x10:
			in.arg = r.u32()
			if uint64(in.arg) >= uint64(len(m.functions)) {
				r.fail(ErrInvalid, "call index")
				break
			}
			t := m.types[m.functions[in.arg].typeIndex]
			pop(t.params)
			height += t.results
		case 0x20, 0x21:
			in.arg = r.u32()
			if uint64(in.arg) >= uint64(sig.params+f.locals) {
				r.fail(ErrInvalid, "local index")
			}
			if in.op == 0x20 {
				height++
			} else {
				pop(1)
			}
		case 0x28, 0x36:
			if m.memory == nil {
				r.fail(ErrInvalid, "memory instruction without memory")
			}
			align := r.u32()
			if align > 2 {
				r.fail(ErrInvalid, "alignment exceeds i32 width")
			}
			in.arg = r.u32()
			if in.op == 0x28 {
				pop(1)
				height++
			} else {
				pop(2)
			}
		case 0x3f, 0x40:
			if m.memory == nil {
				r.fail(ErrInvalid, "memory instruction without memory")
			}
			if r.byte() != 0 {
				r.fail(ErrMalformed, "reserved memory byte")
			}
			if in.op == 0x40 {
				pop(1)
			}
			height++
		case 0x41:
			in.arg = uint32(r.i32())
			height++
		case 0x1a:
			pop(1)
		case 0x45:
			pop(1)
			height++
		case 0x46, 0x47, 0x48, 0x49, 0x4a, 0x4b, 0x4c, 0x4d, 0x4e, 0x4f, 0x6a, 0x6b:
			pop(2)
			height++
		default:
			r.fail(ErrUnsupported, fmt.Sprintf("opcode 0x%x", in.op))
		}
		if height > maxStack {
			r.fail(ErrLimit, "operand stack")
		}
		f.code = append(f.code, in)
	}
	if r.err != nil {
		return r.err
	}
	return fmt.Errorf("%w: missing function end", ErrInvalid)
}
