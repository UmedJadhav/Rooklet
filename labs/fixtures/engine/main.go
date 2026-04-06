// engine is a trusted command used to exercise WASI capabilities, not the HTTP ABI.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

var calls int

func main() {
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		panic(err)
	}
	switch string(b) {
	case "trap":
		panic("intentional guest failure")
	case "loop":
		for {
		}
	case "stdout-flood":
		fmt.Print(strings.Repeat("x", 2<<20))
		return
	case "stderr-flood":
		fmt.Fprint(os.Stderr, strings.Repeat("x", 128<<10))
		return
	case "exit":
		os.Exit(7)
	}
	calls++
	_, err = os.Open("/etc/passwd")
	out := struct {
		Input       string
		Calls       int
		Environment []string
		FileDenied  bool
		Args        []string
	}{string(b), calls, os.Environ(), err != nil, os.Args}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		os.Exit(3)
	}
}
