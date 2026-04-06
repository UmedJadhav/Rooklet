package engine

import (
	"errors"
	"rooklet.local/rooklet/internal/invocation"
)

// validateImportKinds runs only after Wazero validation. Its small bounded scan
// fills a public metadata gap: CompiledModule lists function/memory imports, but
// not table/global imports. It never executes start code or substitutes for the
// engine validator. Names are slices of already bounded immutable artifact bytes.
func validateImportKinds(binary string, profile Profile) error {
	bad := func() error { return failure(invocation.InvalidABI, errors.New("unsupported import kind")) }
	rest := binary[8:]
	for len(rest) > 0 {
		id := rest[0]
		rest = rest[1:]
		size, ok := readU32(&rest)
		if !ok || uint64(size) > uint64(len(rest)) {
			return bad()
		}
		section := rest[:int(size)]
		rest = rest[int(size):]
		if id != 2 {
			continue
		}
		count, ok := readU32(&section)
		if !ok {
			return bad()
		}
		if profile == Pure && count != 0 {
			return bad()
		}
		for range count {
			for range 2 {
				size, ok := readU32(&section)
				if !ok || uint64(size) > uint64(len(section)) {
					return bad()
				}
				section = section[int(size):]
			}
			if len(section) == 0 || section[0] != 0 {
				return bad()
			}
			section = section[1:]
			if _, ok := readU32(&section); !ok {
				return bad()
			}
		}
		if len(section) != 0 {
			return bad()
		}
		return nil
	}
	return nil
}
func readU32(s *string) (uint32, bool) {
	var n uint32
	for i := 0; i < 5; i++ {
		if len(*s) == 0 {
			return 0, false
		}
		b := (*s)[0]
		*s = (*s)[1:]
		if i == 4 && b > 15 {
			return 0, false
		}
		n |= uint32(b&127) << uint(i*7)
		if b&128 == 0 {
			return n, true
		}
	}
	return 0, false
}
