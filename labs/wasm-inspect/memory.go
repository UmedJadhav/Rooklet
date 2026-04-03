package wasm

import "fmt"

const PageSize = 65536
const MaxMemoryPages = 16

// Use widened effective addresses and subtraction, never host-int address+size.
func (i *Instance) memoryRange(start, size uint64) ([]byte, error) {
	n := uint64(len(i.memory))
	if start > n || size > n-start {
		return nil, fmt.Errorf("%w: memory out of bounds", ErrTrap)
	}
	return i.memory[int(start):int(start+size)], nil
}

// ReadMemory gives the host an owned copy, never a borrowed guest slice.
func (i *Instance) ReadMemory(offset, length uint32) ([]byte, error) {
	b, e := i.memoryRange(uint64(offset), uint64(length))
	if e != nil {
		return nil, e
	}
	return append([]byte(nil), b...), nil
}
