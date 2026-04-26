// A bounded teaching reproduction, never imported by production code.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

const harnessLimit = 4096

// protobufRequest reproduces proto/types.proto fields Body=1, Method=2, URL=3.
// Remaining original fields are omitted (proto3 defaults); no generated actor
// dependency is needed to encode this valid original HTTPRequest message.
func protobufRequest(body []byte, method, url string) ([]byte, error) {
	if len(body)+len(method)+len(url) > harnessLimit-32 {
		return nil, errors.New("harness input bound")
	}
	var out []byte
	for i, field := range [][]byte{body, []byte(method), []byte(url)} {
		out = append(out, byte((i+1)<<3|2))
		out = binary.AppendUvarint(out, uint64(len(field)))
		out = append(out, field...)
	}
	return out, nil
}
func trailer(body []byte, status uint32) []byte {
	b := append([]byte(nil), body...)
	b = binary.LittleEndian.AppendUint32(b, status)
	return binary.LittleEndian.AppendUint32(b, uint32(len(body)))
}

// parse preserves original trailing-body/log splitting and lack of status
// validation; the harness adds a cap BEFORE copying/reading excessive output.
func parse(b []byte) (logs, body []byte, status uint32, err error) {
	if len(b) > harnessLimit {
		return nil, nil, 0, errors.New("harness output bound (original ReadAll unbounded)")
	}
	if len(b) < 8 {
		return nil, nil, 0, errors.New("truncated trailer")
	}
	end := len(b) - 8
	status = binary.LittleEndian.Uint32(b[end:])
	n := binary.LittleEndian.Uint32(b[end+4:])
	if uint64(n) > uint64(end) {
		return nil, nil, status, errors.New("length exceeds available bytes")
	}
	start := end - int(n)
	return b[:start], b[start:end], status, nil
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "guest" {
		if err := legacyGuest(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	req, _ := protobufRequest([]byte{0, 255}, "POST", "/café?q=1")
	fmt.Printf("original protobuf stdin: %x\n", req)
	var out bytes.Buffer
	if err := legacyGuest(bytes.NewReader(req), &out); err != nil {
		panic(err)
	}
	_, body, status, err := parse(out.Bytes())
	fmt.Printf("stdin guest roundtrip: body=%x default-status=%d error=%v\n", body, status, err)
	cases := map[string][]byte{
		"valid":                        trailer([]byte("OK"), 200),
		"default status zero":          trailer([]byte("OK"), 0),
		"truncated":                    {1, 2},
		"excessive":                    bytes.Repeat([]byte{'x'}, harnessLimit+1),
		"leading log supported":        append([]byte("log\n"), trailer([]byte("OK"), 200)...),
		"interleaved log changes body": append(append([]byte("Olog\nK"), trailer([]byte("OK"), 200)[2:]...), []byte{}...),
		"after trailer log":            append(trailer([]byte("OK"), 200), []byte("log\n")...),
	}
	bad := trailer([]byte("OK"), 200)
	binary.LittleEndian.PutUint32(bad[len(bad)-4:], 100)
	cases["false length"] = bad
	for _, name := range []string{"valid", "default status zero", "truncated", "false length", "excessive", "leading log supported", "interleaved log changes body", "after trailer log"} {
		logs, body, status, err := parse(cases[name])
		fmt.Printf("%s: status=%d logs=%q body=%q error=%v\n", name, status, logs, body, err)
	}
}

// legacyGuest is runnable with real stdin/stdout (`go run ./labs/legacy-abi guest`).
// Its minimal protobuf reader accepts original length-delimited fields; unknown
// length-delimited fields are skipped. Other wire types are outside this lab.
func legacyGuest(in io.Reader, out io.Writer) error {
	buffer := make([]byte, harnessLimit+1)
	n, err := io.ReadFull(in, buffer)
	if n > harnessLimit {
		return errors.New("harness input bound")
	}
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	rest := buffer[:n]
	var body []byte
	for len(rest) > 0 {
		key, k := binary.Uvarint(rest)
		if k <= 0 || key>>3 == 0 || key&7 != 2 {
			return errors.New("invalid lab protobuf field")
		}
		rest = rest[k:]
		size, k := binary.Uvarint(rest)
		if k <= 0 {
			return errors.New("truncated protobuf length")
		}
		rest = rest[k:]
		if size > uint64(len(rest)) {
			return errors.New("truncated protobuf field")
		}
		value := rest[:int(size)]
		rest = rest[int(size):]
		if key>>3 == 1 {
			body = value
		}
	}
	// Original SDK defaults status to zero if the echo handler never WriteHeaders.
	frame := trailer(body, 0)
	n, err = out.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}
