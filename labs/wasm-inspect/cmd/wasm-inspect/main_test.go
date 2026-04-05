package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDemo(t *testing.T) {
	var b bytes.Buffer
	if err := run([]string{"demo", "../../testdata"}, &b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"add(20,22): [42]", "validation: function 0: validation error", "out-of-bounds: guest trap", "missing capability: import linking error", "explicit host log: \"hello\"", "signed 0xffffffff < 1: [1]", "unsigned 0xffffffff < 1: [0]", "infinite loop: instruction budget exhausted"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("missing %q in %s", want, b.String())
		}
	}
}
func TestRun(t *testing.T) {
	var b bytes.Buffer
	if e := run([]string{"run", "../../testdata/add.wasm", "add", "-1", "1"}, &b); e != nil || b.String() != "[0]\n" {
		t.Fatal(b.String(), e)
	}
}
