// wasm-inspect is a teaching CLI, deliberately separate from cmd/rooklet.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	wasm "rooklet.local/wasm-inspect"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func read(path string) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, wasm.MaxModuleBytes+1))
	if e != nil {
		return nil, e
	}
	if len(b) > wasm.MaxModuleBytes {
		return nil, fmt.Errorf("%w: input file", wasm.ErrLimit)
	}
	return b, nil
}
func load(path string) (*wasm.Module, error) {
	b, e := read(path)
	if e != nil {
		return nil, e
	}
	return wasm.Parse(b)
}
func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: wasm-inspect inspect FILE | run [-budget N] FILE EXPORT [i32...] | demo [fixture-directory]")
	}
	switch args[0] {
	case "inspect":
		if len(args) != 2 {
			return errors.New("inspect requires FILE")
		}
		m, e := load(args[1])
		if e != nil {
			return e
		}
		return m.Inspect(out)
	case "run":
		flags := flag.NewFlagSet("run", flag.ContinueOnError)
		flags.SetOutput(out)
		budget := flags.Uint64("budget", 10000, "instruction budget")
		if e := flags.Parse(args[1:]); e != nil {
			return e
		}
		a := flags.Args()
		if len(a) < 2 {
			return errors.New("run requires FILE EXPORT [i32...]")
		}
		m, e := load(a[0])
		if e != nil {
			return e
		}
		i, e := m.Instantiate(wasm.Host{})
		if e != nil {
			return e
		}
		values := make([]uint32, len(a)-2)
		for j, s := range a[2:] {
			if strings.HasPrefix(s, "-") {
				v, e := strconv.ParseInt(s, 0, 32)
				if e != nil {
					return e
				}
				values[j] = uint32(v)
			} else {
				v, e := strconv.ParseUint(s, 0, 32)
				if e != nil {
					return e
				}
				values[j] = uint32(v)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		v, e := i.Invoke(ctx, a[1], values, *budget)
		if e != nil {
			return e
		}
		_, e = fmt.Fprintln(out, v)
		return e
	case "demo":
		dir := "testdata"
		if len(args) > 2 {
			return errors.New("demo takes at most one fixture directory")
		}
		if len(args) == 2 {
			dir = args[1]
		}
		return demo(out, dir)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
func demo(out io.Writer, dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	expect := func(label string, err, want error) error {
		if !errors.Is(err, want) {
			return fmt.Errorf("%s: expected %v, got %v", label, want, err)
		}
		_, e := fmt.Fprintf(out, "%s: %v\n", label, err)
		return e
	}
	add, e := read(filepath.Join(dir, "add.wasm"))
	if e != nil {
		return e
	}
	m, e := wasm.Parse(add)
	if e != nil {
		return e
	}
	if e = m.Inspect(out); e != nil {
		return e
	}
	i, e := m.Instantiate(wasm.Host{})
	if e != nil {
		return e
	}
	v, e := i.Invoke(ctx, "add", []uint32{20, 22}, 100)
	if e != nil {
		return e
	}
	fmt.Fprintf(out, "add(20,22): %v\n", v)
	add[0x24] = 2
	_, e = wasm.Parse(add)
	if e = expect("validation", e, wasm.ErrInvalid); e != nil {
		return e
	}
	m, e = load(filepath.Join(dir, "memory.wasm"))
	if e != nil {
		return e
	}
	i, e = m.Instantiate(wasm.Host{})
	if e != nil {
		return e
	}
	_, e = i.Invoke(ctx, "load", []uint32{65533}, 100)
	if e = expect("out-of-bounds", e, wasm.ErrTrap); e != nil {
		return e
	}
	m, e = load(filepath.Join(dir, "log.wasm"))
	if e != nil {
		return e
	}
	_, e = m.Instantiate(wasm.Host{})
	if e = expect("missing capability", e, wasm.ErrLink); e != nil {
		return e
	}
	i, e = m.Instantiate(wasm.Host{Log: func(_ context.Context, b []byte) error {
		_, e := fmt.Fprintf(out, "explicit host log: %q\n", b)
		return e
	}})
	if e != nil {
		return e
	}
	if _, e = i.Invoke(ctx, "run", nil, 100); e != nil {
		return e
	}
	m, e = load(filepath.Join(dir, "control.wasm"))
	if e != nil {
		return e
	}
	i, e = m.Instantiate(wasm.Host{})
	if e != nil {
		return e
	}
	for _, name := range []string{"signed", "unsigned"} {
		v, e = i.Invoke(ctx, name, []uint32{0xffffffff, 1}, 100)
		if e != nil {
			return e
		}
		fmt.Fprintf(out, "%s 0xffffffff < 1: %v\n", name, v)
	}
	_, e = i.Invoke(ctx, "infinite", nil, 100)
	return expect("infinite loop", e, wasm.ErrBudget)
}
