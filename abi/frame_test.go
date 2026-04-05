package abi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/quick"
)

func sample() Request {
	return Request{Method: "POST", EscapedPath: "/caf%C3%A9/%2F", RawQuery: "x=%FF&a=1&a=2&empty=", Metadata: Metadata{"id-1", 12345}, Headers: []Header{{"X-Test", "a"}, {"X-Test", "b"}}, Body: []byte{0, 255, 128}}
}
func TestRoundTrips(t *testing.T) {
	r := sample()
	b, e := EncodeRequest(r)
	if e != nil {
		t.Fatal(e)
	}
	got, e := DecodeRequest(b)
	if e != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("%+v %v", got, e)
	}
	for _, body := range [][]byte{{}, {0, 255}, bytes.Repeat([]byte{42}, MaxBodyBytes)} {
		v := Response{Status: 200, Headers: []Header{{"Set-Cookie", "a=1"}, {"Set-Cookie", "b=2"}}, Body: body}
		b, e := EncodeResponse(v)
		if e != nil {
			t.Fatal(e)
		}
		got, e := DecodeResponse(b)
		if e != nil || !reflect.DeepEqual(got, v) {
			t.Fatalf("roundtrip %v", e)
		}
	}
}
func TestMalformedAndCompatibility(t *testing.T) {
	request, _ := EncodeRequest(sample())
	response, _ := EncodeResponse(Response{Status: 200})
	for _, b := range [][]byte{request, response} {
		for i := 0; i < len(b); i++ {
			var e error
			if b[6] == 1 {
				_, e = DecodeRequest(b[:i])
			} else {
				_, e = DecodeResponse(b[:i])
			}
			if e == nil {
				t.Fatalf("accepted truncation %d", i)
			}
		}
	}
	for _, mutate := range []func([]byte) []byte{
		func(b []byte) []byte { b[0] = 'X'; return b }, func(b []byte) []byte { b[6] = 1; return b }, func(b []byte) []byte { return append(b, 0) }, func(b []byte) []byte { binary.LittleEndian.PutUint32(b[8:], MaxFrameBytes); return b }, func(b []byte) []byte { binary.LittleEndian.PutUint32(b[12:], 0); return b }, func(b []byte) []byte { binary.LittleEndian.PutUint32(b[16:], 0xffffffff); return b },
	} {
		if _, e := DecodeResponse(mutate(bytes.Clone(response))); e == nil {
			t.Fatal("accepted malformed response")
		}
	}
	v2 := bytes.Clone(response)
	v2[4] = 2
	if _, e := DecodeResponse(v2); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	if _, e := DecodeResponse(request); e == nil {
		t.Fatal("wrong kind")
	}
}
func TestHeaderBoundary(t *testing.T) {
	h := []Header{{"cOnNeCtIoN", "X-Secret, keep-alive"}, {"X-secret", "bad"}, {"Set-Cookie", "a=1"}, {"Set-Cookie", "b=2"}, {"Transfer-Encoding", "chunked"}, {"Content-Length", "999"}}
	clean, e := CleanHeaders(h)
	if e != nil || !reflect.DeepEqual(clean, h[2:4]) {
		t.Fatalf("%v %v", clean, e)
	}
	for _, h := range [][]Header{{{"Bad Name", "x"}}, {{"X", "x\r\ny"}}, {{"X", "\x00"}}, {{"X", "\xff"}}, {{"Connection", "X,,Y"}}, {{"Connection", "bad name"}}, make([]Header, MaxHeaders+1), {{"X", strings.Repeat("a", MaxValueBytes+1)}}} {
		if _, e := CleanHeaders(h); e == nil {
			t.Fatal("invalid headers accepted")
		}
	}
	for _, s := range []int{0, 101, 199, 600, -1} {
		if _, e := EncodeResponse(Response{Status: s}); e == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []int{204, 205, 304} {
		if _, e := EncodeResponse(Response{Status: s, Body: []byte{1}}); e == nil {
			t.Fatal(s)
		}
	}
}

type headerOnly struct {
	b     []byte
	reads int
}

func (r *headerOnly) Read(p []byte) (int, error) {
	r.reads++
	if len(r.b) == 0 {
		panic("oversized payload read")
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}
func TestLengthCheckedBeforeRead(t *testing.T) {
	b, _ := EncodeResponse(Response{Status: 200})
	binary.LittleEndian.PutUint32(b[8:], 0xffffffff)
	r := &headerOnly{b: b[:12]}
	if _, e := ReadResponse(r); !errors.Is(e, ErrLimit) || r.reads != 1 {
		t.Fatal(e)
	}
}
func TestMaximumRequestAndBounds(t *testing.T) {
	r := sample()
	r.Body = make([]byte, MaxBodyBytes)
	r.Method = strings.Repeat("M", 32)
	r.Metadata.InvocationID = strings.Repeat("i", 128)
	r.EscapedPath = "/" + strings.Repeat("a", MaxTargetBytes-1)
	r.RawQuery = strings.Repeat("q", MaxTargetBytes)
	r.Headers = nil
	for i := 0; i < 3; i++ {
		r.Headers = append(r.Headers, Header{"X", strings.Repeat("h", 8192)})
	}
	r.Headers = append(r.Headers, Header{"X", strings.Repeat("h", 8152)})
	b, e := EncodeRequest(r)
	if e != nil || len(b) != 1032392 || len(b) > MaxFrameBytes {
		t.Fatalf("%d %v", len(b), e)
	}
	if _, e := DecodeRequest(b); e != nil {
		t.Fatal(e)
	}
	r.Body = append(r.Body, 0)
	if _, e := EncodeRequest(r); e != ErrLimit {
		t.Fatal(e)
	}
	for _, path := range []string{"/café", "/%xx", "x", "/x?y", "/x#y", "/back\\slash", "/brace{"} {
		r = sample()
		r.EscapedPath = path
		if _, e := EncodeRequest(r); e == nil {
			t.Fatal(path)
		}
	}
}
func TestBodyProperty(t *testing.T) {
	if e := quick.Check(func(body []byte) bool {
		b, e := EncodeResponse(Response{Status: 200, Body: body})
		if e != nil {
			return false
		}
		r, e := DecodeResponse(b)
		return e == nil && bytes.Equal(body, r.Body)
	}, nil); e != nil {
		t.Fatal(e)
	}
}
func FuzzFrames(f *testing.F) {
	b, _ := EncodeRequest(sample())
	r, _ := EncodeResponse(Response{Status: 200, Body: []byte{0, 255}})
	f.Add(b)
	f.Add(r)
	f.Add([]byte("RKLT"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > MaxFrameBytes+1 {
			return
		}
		if r, e := DecodeRequest(b); e == nil {
			encoded, e := EncodeRequest(r)
			if e != nil {
				t.Fatal(e)
			}
			if _, e := ReadRequest(io.LimitReader(bytes.NewReader(encoded), int64(len(encoded)))); e != nil {
				t.Fatal(e)
			}
		}
		if r, e := DecodeResponse(b); e == nil {
			encoded, e := EncodeResponse(r)
			if e != nil {
				t.Fatal(e)
			}
			if _, e := DecodeResponse(encoded); e != nil {
				t.Fatal(e)
			}
		}
	})
}

// Independent bytes prevent a shared encoder/decoder layout bug from satisfying
// every round-trip property. Empty status-200 response: payload length 12.
func TestGoldenFrame(t *testing.T) {
	want := []byte{'R', 'K', 'L', 'T', 1, 0, 2, 0, 12, 0, 0, 0, 200, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	b, err := EncodeResponse(Response{Status: 200})
	if err != nil || !bytes.Equal(b, want) {
		t.Fatalf("%x %v", b, err)
	}
	if r, err := DecodeResponse(want); err != nil || r.Status != 200 || len(r.Body) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}
