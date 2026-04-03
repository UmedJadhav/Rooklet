package wasm

import (
	"context"
	"encoding/binary"
	"fmt"
)

const MaxCallDepth = 128
const MaxInstructions = 10_000_000

type label struct {
	op                          byte
	height, results, start, end int
}
type frame struct {
	function, pc  int
	locals, stack []uint32
	labels        []label
}

// Instance owns mutable guest state. Its caller must serialize Invoke calls.
// Separate instances may safely share a parsed Module.
type Instance struct {
	module *Module
	memory []byte
	host   Host
}

// Host grants the sole optional capability. Log receives an owned bounded copy.
// A callback must honor ctx; the lab cannot forcibly stop arbitrary host Go code.
type Host struct {
	Log func(context.Context, []byte) error
}

func (m *Module) Instantiate(host Host) (*Instance, error) {
	if !m.validated {
		return nil, fmt.Errorf("%w: use Parse before Instantiate", ErrInvalid)
	}
	for _, f := range m.functions {
		if f.imported && (f.importModule != "env" || f.importName != "log" || host.Log == nil || m.memory == nil) {
			return nil, fmt.Errorf("%w: require env.log capability", ErrLink)
		}
	}

	i := &Instance{module: m, host: host}
	if m.memory != nil {
		i.memory = make([]byte, uint64(m.memory.min)*PageSize)
	}
	for _, d := range m.data {
		b, err := i.memoryRange(uint64(d.offset), uint64(len(d.data)))
		if err != nil {
			return nil, err
		}
		copy(b, d.data)
	}
	return i, nil
}

func (m *Module) newFrame(index int, args []uint32) frame {
	f := m.functions[index]
	sig := m.types[f.typeIndex]
	locals := make([]uint32, sig.params+f.locals)
	copy(locals, args)
	return frame{function: index, locals: locals, labels: []label{{op: 0xff, results: sig.results, end: len(f.code) - 1}}}
}

// Invoke uses one instruction budget across all calls. Budget is not a wall
// deadline: cancellation is independently checked before every instruction.
func (i *Instance) Invoke(ctx context.Context, name string, args []uint32, budget uint64) ([]uint32, error) {
	if budget == 0 || budget > MaxInstructions {
		return nil, fmt.Errorf("%w: budget must be 1..%d", ErrLimit, MaxInstructions)
	}
	m := i.module
	index := -1
	for _, e := range m.exports {
		if e.name == name && e.kind == 0 {
			index = int(e.index)
			break
		}
	}
	if index < 0 {
		return nil, fmt.Errorf("%w: unknown function export %q", ErrLink, name)
	}
	sig := m.types[m.functions[index].typeIndex]
	if len(args) != sig.params {
		return nil, fmt.Errorf("%w: argument arity", ErrInvalid)
	}
	frames := []frame{m.newFrame(index, args)}
	logged := uint64(0)
	for len(frames) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if budget == 0 {
			return nil, ErrBudget
		}
		budget--
		f := &frames[len(frames)-1]
		fn := m.functions[f.function]
		if fn.imported {
			size := uint64(f.locals[1])
			if size > MaxLogBytes || logged+size > MaxInvocationLogBytes {
				return nil, fmt.Errorf("%w: log bytes", ErrLimit)
			}
			payload, err := i.ReadMemory(f.locals[0], f.locals[1])
			if err != nil {
				return nil, err
			}
			logged += size
			if err = i.host.Log(ctx, payload); err != nil {
				return nil, fmt.Errorf("host log: %w", err)
			}
			frames = frames[:len(frames)-1]
			if len(frames) == 0 {
				return nil, nil
			}
			continue
		}
		code := fn.code
		in := code[f.pc]
		f.pc++
		pop := func() uint32 { n := len(f.stack) - 1; v := f.stack[n]; f.stack = f.stack[:n]; return v }
		push := func(v uint32) { f.stack = append(f.stack, v) }
		switch in.op {
		case 0x02, 0x03:
			f.labels = append(f.labels, label{in.op, len(f.stack), in.results, f.pc, in.end})
		case 0x0b:
			f.labels = f.labels[:len(f.labels)-1]
			if len(f.labels) == 0 {
				result := f.stack
				frames = frames[:len(frames)-1]
				if len(frames) == 0 {
					return result, nil
				}
				caller := &frames[len(frames)-1]
				caller.stack = append(caller.stack, result...)
			}
		case 0x0d:
			if pop() != 0 {
				target := len(f.labels) - 1 - int(in.arg)
				l := f.labels[target]
				arity := l.results
				if l.op == 0x03 {
					arity = 0
				}
				var result uint32
				if arity == 1 {
					result = pop()
				}
				f.stack = f.stack[:l.height]
				if arity == 1 {
					push(result)
				}
				if l.op == 0x03 {
					f.labels = f.labels[:target+1]
					f.pc = l.start
				} else {
					f.labels = f.labels[:target+1]
					f.pc = l.end
				}
			}
		case 0x10:
			if len(frames) >= MaxCallDepth {
				return nil, fmt.Errorf("%w: call depth", ErrLimit)
			}
			callee := m.types[m.functions[in.arg].typeIndex]
			base := len(f.stack) - callee.params
			next := m.newFrame(int(in.arg), f.stack[base:])
			f.stack = f.stack[:base]
			frames = append(frames, next)
		case 0x20:
			push(f.locals[in.arg])
		case 0x21:
			f.locals[in.arg] = pop()
		case 0x28:
			addr := uint64(pop()) + uint64(in.arg)
			b, err := i.memoryRange(addr, 4)
			if err != nil {
				return nil, err
			}
			push(binary.LittleEndian.Uint32(b))
		case 0x36:
			value := pop()
			addr := uint64(pop()) + uint64(in.arg)
			b, err := i.memoryRange(addr, 4)
			if err != nil {
				return nil, err
			}
			binary.LittleEndian.PutUint32(b, value)
		case 0x3f:
			push(uint32(len(i.memory) / PageSize))
		case 0x40:
			delta := pop()
			old := uint32(len(i.memory) / PageSize)
			if delta > m.memory.max-old {
				push(0xffffffff)
			} else {
				i.memory = append(i.memory, make([]byte, uint64(delta)*PageSize)...)
				push(old)
			}
		case 0x41:
			push(in.arg)
		case 0x1a:
			pop()
		case 0x45:
			push(bool32(pop() == 0))
		case 0x6a:
			b, a := pop(), pop()
			push(a + b)
		case 0x6b:
			b, a := pop(), pop()
			push(a - b)
		case 0x46, 0x47, 0x48, 0x49, 0x4a, 0x4b, 0x4c, 0x4d, 0x4e, 0x4f:
			b, a := pop(), pop()
			var result bool
			switch in.op {
			case 0x46:
				result = a == b
			case 0x47:
				result = a != b
			case 0x48:
				result = int32(a) < int32(b)
			case 0x49:
				result = a < b
			case 0x4a:
				result = int32(a) > int32(b)
			case 0x4b:
				result = a > b
			case 0x4c:
				result = int32(a) <= int32(b)
			case 0x4d:
				result = a <= b
			case 0x4e:
				result = int32(a) >= int32(b)
			case 0x4f:
				result = a >= b
			}
			push(bool32(result))
		default:
			return nil, fmt.Errorf("%w: internal unvalidated opcode", ErrInvalid)
		}
	}
	return nil, fmt.Errorf("%w: missing return", ErrInvalid)
}
func bool32(v bool) uint32 {
	if v {
		return 1
	}
	return 0
}
