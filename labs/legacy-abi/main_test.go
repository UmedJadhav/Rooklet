package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestOriginalWire(t *testing.T) {
	b, e := protobufRequest([]byte("x"), "GET", "/")
	want := []byte{10, 1, 'x', 18, 3, 'G', 'E', 'T', 26, 1, '/'}
	if e != nil || !bytes.Equal(b, want) {
		t.Fatalf("%x %v", b, e)
	}
	for _, status := range []uint32{0, 99, 200, 999} {
		_, body, s, e := parse(trailer([]byte("OK"), status))
		if e != nil || s != status || string(body) != "OK" {
			t.Fatal("legacy status acceptance changed")
		}
	}
}
func TestFailuresAndAmbiguity(t *testing.T) {
	bad := trailer([]byte("OK"), 200)
	binary.LittleEndian.PutUint32(bad[len(bad)-4:], 999)
	for _, b := range [][]byte{{}, {1, 2}, bad, bytes.Repeat([]byte{0}, harnessLimit+1), append(trailer([]byte("OK"), 200), []byte("log\n")...)} {
		if _, _, _, e := parse(b); e == nil {
			t.Fatal("expected failure")
		}
	}
	logs, body, _, e := parse(append([]byte("log\n"), trailer([]byte("OK"), 200)...))
	if e != nil || string(logs) != "log\n" || string(body) != "OK" {
		t.Fatal("leading logs are supported")
	}
	b := append([]byte("Olog\nK"), trailer([]byte("OK"), 200)[2:]...)
	_, body, _, e = parse(b)
	if e != nil || string(body) == "OK" {
		t.Fatal("expected silent corruption")
	}
}

func TestStdinGuest(t *testing.T) {
	request, err := protobufRequest([]byte{0, 255}, "POST", "/x")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := legacyGuest(bytes.NewReader(request), &out); err != nil {
		t.Fatal(err)
	}
	_, body, status, err := parse(out.Bytes())
	if err != nil || status != 0 || !bytes.Equal(body, []byte{0, 255}) {
		t.Fatalf("%x %d %v", body, status, err)
	}
	for _, input := range [][]byte{{10, 100, 1}, {10, 0xff}, bytes.Repeat([]byte{1}, harnessLimit+1)} {
		if err := legacyGuest(bytes.NewReader(input), &out); err == nil {
			t.Fatal("accepted invalid protobuf")
		}
	}
}
