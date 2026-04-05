package sdk

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"rooklet.local/rooklet/abi"
	"strings"
	"testing"
	"time"
)

func run(h http.HandlerFunc) (abi.Response, []byte, error) {
	b, _ := abi.EncodeRequest(abi.Request{Method: "POST", EscapedPath: "/caf%C3%A9/%2F", RawQuery: "a=1&a=2&q=%FF", Metadata: abi.Metadata{InvocationID: "opaque", DeadlineUnixMilli: time.Now().Add(time.Minute).UnixMilli()}, Body: []byte{0, 255}})
	var out bytes.Buffer
	e := Serve(context.Background(), bytes.NewReader(b), &out, h)
	if e != nil {
		return abi.Response{}, out.Bytes(), e
	}
	r, e := abi.DecodeResponse(out.Bytes())
	return r, out.Bytes(), e
}
func TestHTTPConformance(t *testing.T) {
	r, _, e := run(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/caf%C3%A9/%2F" || r.URL.Path != "/café//" || r.URL.RawQuery != "a=1&a=2&q=%FF" || InvocationMetadata(r.Context()).InvocationID != "opaque" {
			t.Fatal(r)
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("missing deadline")
		}
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("Connection", "X-Hop")
		w.Header().Set("X-Hop", "drop")
		w.WriteHeader(201)
		w.Header().Set("Late", "absent")
		w.WriteHeader(202)
		if _, e := io.Copy(w, r.Body); e != nil {
			t.Fatal(e)
		}
	})
	if e != nil || r.Status != 201 || len(r.Headers) != 2 || r.Headers[0].Value != "a=1" || r.Headers[1].Value != "b=2" || !bytes.Equal(r.Body, []byte{0, 255}) {
		t.Fatalf("%+v %v", r, e)
	}
	for _, h := range []http.HandlerFunc{func(w http.ResponseWriter, r *http.Request) {}, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")); w.WriteHeader(500) }} {
		r, _, e := run(h)
		if e != nil || r.Status != 200 {
			t.Fatalf("%+v %v", r, e)
		}
	}
}
func TestStickyFailuresEmitNothing(t *testing.T) {
	for _, h := range []http.HandlerFunc{
		func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(0); w.WriteHeader(200) },
		func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X", "bad\r\n"); w.WriteHeader(200) },
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X", strings.Repeat("x", abi.MaxValueBytes+1))
		},
		func(w http.ResponseWriter, r *http.Request) {
			w.Write(make([]byte, abi.MaxBodyBytes))
			w.Write([]byte{1})
		},
		func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204); w.Write([]byte{1}) },
	} {
		_, out, e := run(h)
		if e == nil || len(out) != 0 {
			t.Fatalf("%v %d", e, len(out))
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }
func TestIOErrors(t *testing.T) {
	b, _ := abi.EncodeRequest(abi.Request{Method: "GET", EscapedPath: "/"})
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if e := Serve(context.Background(), bytes.NewReader(b), shortWriter{}, h); !errors.Is(e, io.ErrShortWrite) {
		t.Fatal(e)
	}
	b[4] = 2
	var out bytes.Buffer
	if e := Serve(context.Background(), bytes.NewReader(b), &out, h); e != abi.ErrUnsupported || out.Len() != 0 {
		t.Fatal(e)
	}
}
