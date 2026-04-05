package wasm

import (
	"bytes"
	"context"
	"math/rand"
	"reflect"
	"testing"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

func reference(t testing.TB) wazero.Runtime {
	t.Helper()
	r := wazero.NewRuntimeWithConfig(context.Background(), wazero.NewRuntimeConfigInterpreter().WithCoreFeatures(api.CoreFeaturesV1).WithDebugInfoEnabled(false).WithMemoryLimitPages(MaxMemoryPages).WithCloseOnContextDone(true))
	t.Cleanup(func() {
		if e := r.Close(context.Background()); e != nil {
			t.Error(e)
		}
	})
	return r
}
func compareCall(t *testing.T, i *Instance, other api.Module, name string, args ...uint32) {
	t.Helper()
	a := make([]uint64, len(args))
	for j, v := range args {
		a[j] = uint64(v)
	}
	got, e := i.Invoke(context.Background(), name, args, 100000)
	want, re := other.ExportedFunction(name).Call(context.Background(), a...)
	if (e != nil) != (re != nil) {
		t.Fatalf("%s %v: lab=%v reference=%v", name, args, e, re)
	}
	if e != nil {
		return
	}
	if len(got) != len(want) {
		t.Fatalf("%s arity: %v vs %v", name, got, want)
	}
	for j, v := range got {
		if v != uint32(want[j]) {
			t.Fatalf("%s %v: %v vs %v", name, args, got, want)
		}
	}
}
func TestDifferentialControl(t *testing.T) {
	for _, name := range []string{"add", "control"} {
		t.Run(name, func(t *testing.T) {
			r := reference(t)
			other, e := r.Instantiate(context.Background(), fixture(t, name))
			if e != nil {
				t.Fatal(e)
			}
			i := instance(t, name)
			if name == "add" {
				for _, a := range []uint32{0, 1, 0x7fffffff, 0x80000000, 0xffffffff} {
					for _, b := range []uint32{0, 1, 0x7fffffff, 0x80000000, 0xffffffff} {
						compareCall(t, i, other, "add", a, b)
					}
				}
				return
			}
			for _, fn := range []string{"block_value", "nested", "function_branch"} {
				compareCall(t, i, other, fn)
			}
			for _, v := range []uint32{0, 1, 5, 100} {
				compareCall(t, i, other, "call", v)
				compareCall(t, i, other, "countdown", v)
				compareCall(t, i, other, "fallthrough", v)
			}
			compareCall(t, i, other, "loop_value", 5)
		})
	}
}
func TestDifferentialArithmetic(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	for _, op := range []byte{0x45, 0x46, 0x47, 0x48, 0x49, 0x4a, 0x4b, 0x4c, 0x4d, 0x4e, 0x4f, 0x6a, 0x6b} {
		// Two i32 parameters; unary eqz deliberately ignores the second.
		b := fixture(t, "add")
		if op == 0x45 {
			b = append(append([]byte{}, b[:30]...), 10, 7, 1, 5, 0, 0x20, 0, op, 0x0b)
		} else {
			b[len(b)-2] = op
		}
		m, e := Parse(b)
		if e != nil {
			t.Fatal(e)
		}
		i, e := m.Instantiate(Host{})
		if e != nil {
			t.Fatal(e)
		}
		r := reference(t)
		other, e := r.Instantiate(context.Background(), b)
		if e != nil {
			t.Fatal(e)
		}
		values := []uint32{0, 1, 0x7fffffff, 0x80000000, 0xffffffff}
		for _, a := range values {
			for _, b := range values {
				compareCall(t, i, other, "add", a, b)
			}
		}
		for n := 0; n < 200; n++ {
			compareCall(t, i, other, "add", random.Uint32(), random.Uint32())
		}
	}
}
func TestDifferentialMemory(t *testing.T) {
	r := reference(t)
	other, e := r.Instantiate(context.Background(), fixture(t, "memory"))
	if e != nil {
		t.Fatal(e)
	}
	i := instance(t, "memory")
	compareCall(t, i, other, "load", 0)
	compareCall(t, i, other, "store", 1, 0x12345678)
	compareCall(t, i, other, "load", 1)
	for _, a := range []uint32{65532, 65533, 0xfffffffc, 0xffffffff} {
		compareCall(t, i, other, "offset", a)
		compareCall(t, i, other, "load", a)
	}
	compareCall(t, i, other, "store", 65533, 42)
	for _, d := range []uint32{0, 1, 1, 0xffffffff} {
		compareCall(t, i, other, "grow", d)
		compareCall(t, i, other, "size")
	}
	compareCall(t, i, other, "load", 65536)
	got, e := i.ReadMemory(0, uint32(len(i.memory)))
	if e != nil {
		t.Fatal(e)
	}
	want, ok := other.Memory().Read(0, uint32(len(i.memory)))
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatal("memory mismatch")
	}
}
func TestDifferentialHost(t *testing.T) {
	ctx := context.Background()
	r := reference(t)
	var want, got [][]byte
	_, e := r.NewHostModuleBuilder("env").NewFunctionBuilder().WithFunc(func(ctx context.Context, m api.Module, p, n uint32) {
		b, ok := m.Memory().Read(p, n)
		if !ok {
			panic("out of bounds")
		}
		want = append(want, append([]byte(nil), b...))
	}).Export("log").Instantiate(ctx)
	if e != nil {
		t.Fatal(e)
	}
	other, e := r.Instantiate(ctx, fixture(t, "log"))
	if e != nil {
		t.Fatal(e)
	}
	m, e := Parse(fixture(t, "log"))
	if e != nil {
		t.Fatal(e)
	}
	i, e := m.Instantiate(Host{Log: func(_ context.Context, b []byte) error { got = append(got, b); return nil }})
	if e != nil {
		t.Fatal(e)
	}
	compareCall(t, i, other, "run")
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got, want)
	}
	compareCall(t, i, other, "log", 65535, 2)
}

// This is one-way conformance: the engine supports many things the lab rejects.
func FuzzValidationAgainstWazero(f *testing.F) {
	// Core custom payloads may be empty. Debug metadata is outside the oracle:
	// Wazero 1.12.0 debug parsing reads an empty buffer at EOF as io.EOF.
	f.Add(binaryModule([]byte{0, 4, 'n', 'a', 'm', 'e', 0xff}))
	f.Add(binaryModule([]byte{0, 9, '0', '0', '0', '0', '0', '0', '0', '0', '0'}))
	for _, n := range []string{"add", "control", "memory", "log"} {
		f.Add(fixture(f, n))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > MaxModuleBytes {
			return
		}
		m, e := Parse(b)
		if e != nil {
			return
		}
		r := reference(t)
		c, e := r.CompileModule(context.Background(), executableBytes(b, m))
		if e != nil {
			t.Fatalf("lab accepted engine-invalid binary: %v", e)
		}
		if e = c.Close(context.Background()); e != nil {
			t.Fatal(e)
		}
	})
}

// Custom payloads have no execution semantics. Reference engines may enforce
// optional debug/name metadata grammars even with DWARF disabled. Only remove
// those sections, after our decoder has validated their envelope and UTF-8 name.
// All standard bytes, including padded LEBs, remain untouched for the oracle.
func executableBytes(b []byte, m *Module) []byte {
	out := append([]byte(nil), b[:8]...)
	for j, s := range m.sections {
		end := len(b)
		if j+1 < len(m.sections) {
			end = m.sections[j+1].offset
		}
		if s.id != 0 {
			out = append(out, b[s.offset:end]...)
		}
	}
	return out
}
func TestReferenceCustomMetadata(t *testing.T) {
	b := fixture(t, "add")
	original := append([]byte(nil), b...)
	b = append(b, 0, 6, 4, 'n', 'a', 'm', 'e', 0xff)
	m, e := Parse(b)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(executableBytes(b, m), original) {
		t.Fatal("standard executable bytes changed")
	}
	r := reference(t)
	if _, e = r.CompileModule(context.Background(), b); e != nil {
		t.Logf("reference optional name parser: %v", e)
	}
	c, e := r.CompileModule(context.Background(), executableBytes(b, m))
	if e != nil {
		t.Fatal(e)
	}
	if e = c.Close(context.Background()); e != nil {
		t.Fatal(e)
	}
}
