//go:build wasip1

// Intentional hostile guest for the local Phase 6 experiment; never production.
package main

import (
	"bytes"
	"fmt"
	"os"
	"rooklet.local/rooklet/abi"
)

var retained [][]byte
var sentinel int

func main() {
	r, e := abi.ReadRequest(os.Stdin)
	if e != nil {
		panic(e)
	}
	switch r.EscapedPath {
	case "/loop":
		for {
		}
	case "/memory":
		for {
			b := make([]byte, 1<<20)
			for i := range b {
				b[i] = 1
			}
			retained = append(retained, b)
		}
	case "/logs":
		for i := 0; i < 2048; i++ {
			os.Stderr.Write(bytes.Repeat([]byte("secret-log-content"), 256))
		}
	case "/secret-log":
		os.Stderr.WriteString(os.Getenv("SECRET_API_KEY"))
	case "/env":
		respond(abi.Response{Status: 200, Body: []byte(os.Getenv("APP_GREETING") + "/" + os.Getenv("SECRET_API_KEY") + "/" + os.Getenv("HOME"))})
		return
	case "/files":
		_, e := os.ReadFile("/etc/passwd")
		if e == nil {
			panic("filesystem reachable")
		}
	}
	sentinel++
	respond(abi.Response{Status: 200, Body: []byte(fmt.Sprint(sentinel))})
}

func respond(r abi.Response) {
	b, e := abi.EncodeResponse(r)
	if e != nil {
		panic(e)
	}
	os.Stdout.Write(b)
}
