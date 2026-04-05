// Package abi implements the bounded Rooklet v1 host–guest wire contract.
package abi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	Version          = 1
	FrameHeaderBytes = 12
	MaxFrameBytes    = 1 << 20
	MaxBodyBytes     = 960 << 10
	MaxHeaderBytes   = 32 << 10
	MaxHeaders       = 128
	MaxNameBytes     = 256
	MaxValueBytes    = 8192
	MaxTargetBytes   = 8192
)

var (
	ErrMalformed   = errors.New("abi_malformed")
	ErrLimit       = errors.New("abi_limit")
	ErrUnsupported = errors.New("abi_unsupported")
)

type Header struct{ Name, Value string }
type Metadata struct {
	InvocationID      string
	DeadlineUnixMilli int64
}
type Request struct {
	Method, EscapedPath, RawQuery string
	Metadata                      Metadata
	Headers                       []Header
	Body                          []byte
}
type Response struct {
	Status  int
	Headers []Header
	Body    []byte
}

func token(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			continue
		}
		return false
	}
	return true
}
func target(s string, path bool) bool {
	if len(s) > MaxTargetBytes || path && (s == "" || s[0] != '/') {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 32 || c >= 127 || c == '#' || path && c == '?' {
			return false
		}
	}
	decoded, err := url.PathUnescape(s)
	if err != nil {
		return false
	}
	if path {
		// The SDK must preserve the accepted raw spelling, including percent case.
		// Reject characters for which net/url would silently choose a new escape.
		u := url.URL{Path: decoded, RawPath: s}
		return u.EscapedPath() == s
	}
	return true
}
func validHeaders(h []Header) (int, error) {
	if len(h) > MaxHeaders {
		return 0, ErrLimit
	}
	n := 4
	for _, p := range h {
		if len(p.Name) > MaxNameBytes || len(p.Value) > MaxValueBytes {
			return 0, ErrLimit
		}
		if !token(p.Name) || !utf8.ValidString(p.Value) {
			return 0, ErrMalformed
		}
		for i := 0; i < len(p.Value); i++ {
			c := p.Value[i]
			if c < 32 && c != '\t' || c == 127 {
				return 0, ErrMalformed
			}
		}
		n += 8 + len(p.Name) + len(p.Value)
		if n > MaxHeaderBytes {
			return 0, ErrLimit
		}
		if strings.EqualFold(p.Name, "Connection") {
			for _, v := range strings.Split(p.Value, ",") {
				if !token(strings.TrimSpace(v)) {
					return 0, ErrMalformed
				}
			}
		}
	}
	return n, nil
}

// CleanHeaders validates before copying or filtering. Even discarded input counts
// against limits, so hop-by-hop floods cannot bypass admission.
func CleanHeaders(h []Header) ([]Header, error) {
	if _, err := validHeaders(h); err != nil {
		return nil, err
	}
	drop := map[string]bool{"connection": true, "proxy-connection": true, "keep-alive": true, "proxy-authenticate": true, "proxy-authorization": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true, "content-length": true}
	for _, p := range h {
		if strings.EqualFold(p.Name, "Connection") {
			for _, v := range strings.Split(p.Value, ",") {
				drop[strings.ToLower(strings.TrimSpace(v))] = true
			}
		}
	}
	out := make([]Header, 0, len(h))
	for _, p := range h {
		if !drop[strings.ToLower(p.Name)] {
			out = append(out, p)
		}
	}
	return out, nil
}
func requestSize(r Request) (int, error) {
	if len(r.Method) > 32 || len(r.Metadata.InvocationID) > 128 || len(r.Body) > MaxBodyBytes {
		return 0, ErrLimit
	}
	if !token(r.Method) || !target(r.EscapedPath, true) || !target(r.RawQuery, false) || r.Metadata.InvocationID != "" && !token(r.Metadata.InvocationID) || r.Metadata.DeadlineUnixMilli < 0 {
		return 0, ErrMalformed
	}
	h, e := validHeaders(r.Headers)
	return 20 + len(r.Method) + len(r.EscapedPath) + len(r.RawQuery) + len(r.Metadata.InvocationID) + 8 + h + len(r.Body), e
}
func responseSize(r Response) (int, error) {
	if len(r.Body) > MaxBodyBytes {
		return 0, ErrLimit
	}
	if r.Status < 200 || r.Status > 599 || (r.Status == 204 || r.Status == 205 || r.Status == 304) && len(r.Body) > 0 {
		return 0, ErrMalformed
	}
	h, e := validHeaders(r.Headers)
	return 8 + h + len(r.Body), e
}
func start(kind uint16, n int) ([]byte, error) {
	if n > MaxFrameBytes-FrameHeaderBytes {
		return nil, ErrLimit
	}
	b := make([]byte, 0, n+FrameHeaderBytes)
	b = append(b, "RKLT"...)
	b = binary.LittleEndian.AppendUint16(b, Version)
	b = binary.LittleEndian.AppendUint16(b, kind)
	b = binary.LittleEndian.AppendUint32(b, uint32(n))
	return b, nil
}
func field(b []byte, s string) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}
func headers(b []byte, h []Header) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(h)))
	for _, p := range h {
		b = field(b, p.Name)
		b = field(b, p.Value)
	}
	return b
}
func body(b, p []byte) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(p)))
	return append(b, p...)
}
func EncodeRequest(r Request) ([]byte, error) {
	if _, e := requestSize(r); e != nil {
		return nil, e
	}
	h, e := CleanHeaders(r.Headers)
	if e != nil {
		return nil, e
	}
	r.Headers = h
	n, _ := requestSize(r)
	b, e := start(1, n)
	if e != nil {
		return nil, e
	}
	b = field(b, r.Method)
	b = field(b, r.EscapedPath)
	b = field(b, r.RawQuery)
	b = field(b, r.Metadata.InvocationID)
	b = binary.LittleEndian.AppendUint64(b, uint64(r.Metadata.DeadlineUnixMilli))
	b = headers(b, r.Headers)
	return body(b, r.Body), nil
}
func EncodeResponse(r Response) ([]byte, error) {
	if _, e := responseSize(r); e != nil {
		return nil, e
	}
	h, e := CleanHeaders(r.Headers)
	if e != nil {
		return nil, e
	}
	r.Headers = h
	n, _ := responseSize(r)
	b, e := start(2, n)
	if e != nil {
		return nil, e
	}
	b = binary.LittleEndian.AppendUint32(b, uint32(r.Status))
	b = headers(b, r.Headers)
	return body(b, r.Body), nil
}

// readFrame bounds the declared payload before allocation and requires EOF.
func readFrame(r io.Reader, kind uint16) ([]byte, error) {
	var h [FrameHeaderBytes]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return nil, ErrMalformed
	}
	if string(h[:4]) != "RKLT" {
		return nil, ErrMalformed
	}
	if binary.LittleEndian.Uint16(h[4:]) != Version {
		return nil, ErrUnsupported
	}
	if binary.LittleEndian.Uint16(h[6:]) != kind {
		return nil, ErrMalformed
	}
	n := binary.LittleEndian.Uint32(h[8:])
	if n > MaxFrameBytes-FrameHeaderBytes {
		return nil, ErrLimit
	}
	b := make([]byte, int(n))
	if _, e := io.ReadFull(r, b); e != nil {
		return nil, ErrMalformed
	}
	var extra [1]byte
	if _, e := io.ReadFull(r, extra[:]); e != io.EOF {
		return nil, ErrMalformed
	}
	return b, nil
}

type decoder struct {
	b   []byte
	err error
}

func (d *decoder) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || n > len(d.b) {
		d.err = ErrMalformed
		return nil
	}
	b := d.b[:n]
	d.b = d.b[n:]
	return b
}
func (d *decoder) u32() uint32 {
	b := d.take(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}
func (d *decoder) field(max int) []byte {
	n := d.u32()
	if n > uint32(max) {
		d.err = ErrLimit
		return nil
	}
	return d.take(int(n))
}
func (d *decoder) text(max int) string { return string(d.field(max)) }
func (d *decoder) headers() []Header {
	before := len(d.b)
	n := d.u32()
	if n > MaxHeaders {
		d.err = ErrLimit
		return nil
	}
	// Each pair needs at least two length words before allocating the pair slice.
	if d.err != nil || uint64(n)*8 > uint64(len(d.b)) {
		d.err = ErrMalformed
		return nil
	}
	h := make([]Header, 0, int(n))
	for range n {
		name := d.field(MaxNameBytes)
		value := d.field(MaxValueBytes)
		if before-len(d.b) > MaxHeaderBytes {
			d.err = ErrLimit
		}
		if d.err != nil {
			return nil
		}
		h = append(h, Header{string(name), string(value)})
	}
	return h
}
func ReadRequest(r io.Reader) (Request, error) {
	b, e := readFrame(r, 1)
	if e != nil {
		return Request{}, e
	}
	d := decoder{b: b}
	v := Request{Method: d.text(32), EscapedPath: d.text(MaxTargetBytes), RawQuery: d.text(MaxTargetBytes)}
	v.Metadata.InvocationID = d.text(128)
	if b := d.take(8); b != nil {
		n := binary.LittleEndian.Uint64(b)
		if n > math.MaxInt64 {
			d.err = ErrMalformed
		} else {
			v.Metadata.DeadlineUnixMilli = int64(n)
		}
	}
	v.Headers = d.headers()
	v.Body = d.field(MaxBodyBytes)
	if d.err != nil {
		return Request{}, d.err
	}
	if len(d.b) != 0 {
		return Request{}, ErrMalformed
	}
	if _, e = requestSize(v); e != nil {
		return Request{}, e
	}
	v.Headers, e = CleanHeaders(v.Headers)
	return v, e
}
func ReadResponse(r io.Reader) (Response, error) {
	b, e := readFrame(r, 2)
	if e != nil {
		return Response{}, e
	}
	d := decoder{b: b}
	status := d.u32()
	if status > 599 {
		return Response{}, ErrMalformed
	}
	v := Response{Status: int(status), Headers: d.headers(), Body: d.field(MaxBodyBytes)}
	if d.err != nil {
		return Response{}, d.err
	}
	if len(d.b) != 0 {
		return Response{}, ErrMalformed
	}
	if _, e = responseSize(v); e != nil {
		return Response{}, e
	}
	v.Headers, e = CleanHeaders(v.Headers)
	return v, e
}
func DecodeRequest(b []byte) (Request, error) {
	if len(b) > MaxFrameBytes {
		return Request{}, ErrLimit
	}
	return ReadRequest(bytes.NewReader(b))
}
func DecodeResponse(b []byte) (Response, error) {
	if len(b) > MaxFrameBytes {
		return Response{}, ErrLimit
	}
	return ReadResponse(bytes.NewReader(b))
}
