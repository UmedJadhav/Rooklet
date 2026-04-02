package wasm

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

var (
	ErrMalformed   = errors.New("malformed binary")
	ErrUnsupported = errors.New("unsupported profile feature")
	ErrInvalid     = errors.New("validation error")
	ErrLimit       = errors.New("lab resource limit")
	ErrLink        = errors.New("import linking error")
	ErrTrap        = errors.New("guest trap")
	ErrBudget      = errors.New("instruction budget exhausted")
)

// reader never advances beyond its bounded slice. Sticky errors keep a failed
// immediate from being mistaken for a successful zero-valued read.
type reader struct {
	data []byte
	pos  int
	err  error
}

func (r *reader) fail(kind error, message string) {
	if r.err == nil {
		r.err = fmt.Errorf("%w at byte %d: %s", kind, r.pos, message)
	}
}
func (r *reader) take(n uint32) []byte {
	if r.err != nil {
		return nil
	}
	if uint64(n) > uint64(len(r.data)-r.pos) {
		r.fail(ErrMalformed, "truncated payload")
		return nil
	}
	b := r.data[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return b
}
func (r *reader) byte() byte {
	b := r.take(1)
	if len(b) == 0 {
		return 0
	}
	return b[0]
}
func (r *reader) u32() uint32 {
	var v uint32
	for i := 0; i < 5; i++ {
		b := r.byte()
		if r.err != nil {
			return 0
		}
		if i == 4 && b&0xf0 != 0 {
			r.fail(ErrMalformed, "u32 LEB overflow")
			return 0
		}
		v |= uint32(b&0x7f) << uint(7*i)
		if b&0x80 == 0 {
			return v
		}
	}
	r.fail(ErrMalformed, "u32 LEB too long")
	return 0
}
func (r *reader) i32() int32 {
	var v uint32
	for i := 0; i < 5; i++ {
		b := r.byte()
		if r.err != nil {
			return 0
		}
		if i == 4 && !((b <= 0x07) || (b >= 0x78 && b <= 0x7f)) {
			r.fail(ErrMalformed, "i32 LEB overflow")
			return 0
		}
		v |= uint32(b&0x7f) << uint(7*i)
		if b&0x80 == 0 {
			if i < 4 && b&0x40 != 0 {
				v |= ^uint32(0) << uint(7*(i+1))
			}
			return int32(v)
		}
	}
	r.fail(ErrMalformed, "i32 LEB too long")
	return 0
}
func (r *reader) count(max uint32) uint32 {
	n := r.u32()
	if n > max {
		r.fail(ErrLimit, "vector count")
	}
	if r.err != nil {
		return 0
	}
	return n
}
func (r *reader) name() string {
	n := r.count(4096)
	b := r.take(n)
	if !utf8.Valid(b) {
		r.fail(ErrMalformed, "invalid UTF-8 name")
	}
	return string(b)
}
func (r *reader) done() error {
	if r.err != nil {
		return r.err
	}
	if r.pos != len(r.data) {
		return fmt.Errorf("%w: trailing payload bytes", ErrMalformed)
	}
	return nil
}
