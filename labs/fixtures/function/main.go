// This source is compiled in CI; artifacts/function.wasm is never committed.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"rooklet.local/rooklet/abi"
	sdk "rooklet.local/rooklet/sdk/go"
)

var calls int

func main() {
	// Inspect one bounded frame to select deliberately malicious compatibility
	// fixtures. Production guests normally call sdk.Handle directly.
	request, err := abi.ReadRequest(os.Stdin)
	if err != nil {
		log.Fatal(err)
	}
	switch request.EscapedPath {
	case "/v2":
		frame, _ := abi.EncodeResponse(abi.Response{Status: 200})
		binary.LittleEndian.PutUint16(frame[4:], 2)
		os.Stdout.Write(frame)
		return
	case "/malformed":
		fmt.Print("log on stdout, not a frame")
		return
	case "/invalid-status":
		frame, _ := abi.EncodeResponse(abi.Response{Status: 200})
		binary.LittleEndian.PutUint32(frame[12:], 0)
		os.Stdout.Write(frame)
		return
	case "/invalid-header":
		frame, _ := abi.EncodeResponse(abi.Response{Status: 200, Headers: []abi.Header{{Name: "X", Value: "a"}}})
		frame[29] = '\n'
		os.Stdout.Write(frame)
		return
	case "/hop":
		// Emit raw pairs to test hostile bypass of SDK/encoder sanitization.
		frame, _ := abi.EncodeResponse(abi.Response{Status: 200, Headers: []abi.Header{{Name: "Xxxxxxxxxx", Value: "X-Hop"}, {Name: "X-Hop", Value: "secret"}, {Name: "Set-Cookie", Value: "a=1"}, {Name: "Set-Cookie", Value: "b=2"}}})
		copy(frame[24:34], "Connection")
		os.Stdout.Write(frame)
		return
	case "/trailing":
		frame, _ := abi.EncodeResponse(abi.Response{Status: 200})
		os.Stdout.Write(frame)
		fmt.Print("log")
		return
	case "/sleep":
		time.Sleep(time.Hour)
		return
	}
	// Re-encode to exercise the actual SDK stdin path after selecting the fixture.
	frame, err := abi.EncodeRequest(request)
	if err != nil {
		log.Fatal(err)
	}
	err = sdk.Serve(context.Background(), bytes.NewReader(frame), os.Stdout, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		log.Print("stderr fixture log")
		if r.URL.Path == "/empty" {
			return
		}
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("X-Calls", fmt.Sprint(calls))
		w.Header().Set("X-Path", r.URL.EscapedPath())
		w.Header().Set("X-Query", r.URL.RawQuery)
		w.Header().Set("X-Method", r.Method)
		w.Header()["X-Repeated"] = r.Header.Values("X-Repeated")
		w.Header().Set("X-Invocation", sdk.InvocationMetadata(r.Context()).InvocationID)
		w.WriteHeader(201)
		w.WriteHeader(500)
		if _, e := io.Copy(w, r.Body); e != nil {
			log.Print(e)
		}
	}))
	if err != nil {
		log.Fatal(err)
	}
}
