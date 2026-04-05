// Package sdk runs one net/http handler invocation using Rooklet ABI v1.
package sdk

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"rooklet.local/rooklet/abi"
)

type metadataKey struct{}

// InvocationMetadata returns platform correlation/deadline data, never authority.
func InvocationMetadata(ctx context.Context) abi.Metadata {
	m, _ := ctx.Value(metadataKey{}).(abi.Metadata)
	return m
}

// Handle uses stdin/stdout for a single invocation. Use log.Print or stderr for
// logs; never print to stdout. Propagate its error to a nonzero process exit.
func Handle(h http.Handler) error { return Serve(context.Background(), os.Stdin, os.Stdout, h) }

// Serve is also a conformance seam. in must finish with EOF; the host bounds I/O
// and enforces termination. It emits nothing when request/handler output is invalid.
func Serve(ctx context.Context, in io.Reader, out io.Writer, h http.Handler) error {
	wire, err := abi.ReadRequest(in)
	if err != nil {
		return err
	}
	if h == nil {
		return abi.ErrMalformed
	}
	path, err := url.PathUnescape(wire.EscapedPath)
	if err != nil {
		return abi.ErrMalformed
	}
	ctx = context.WithValue(ctx, metadataKey{}, wire.Metadata)
	if wire.Metadata.DeadlineUnixMilli != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, time.UnixMilli(wire.Metadata.DeadlineUnixMilli))
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	headers, err := abi.ToHTTP(wire.Headers)
	if err != nil {
		return err
	}
	u := &url.URL{Path: path, RawPath: wire.EscapedPath, RawQuery: wire.RawQuery}
	r := (&http.Request{Method: wire.Method, URL: u, Header: headers, Body: io.NopCloser(bytes.NewReader(wire.Body)), ContentLength: int64(len(wire.Body)), RequestURI: u.RequestURI(), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}).WithContext(ctx)
	w := &responseWriter{header: make(http.Header)}
	h.ServeHTTP(w, r)
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return w.err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	frame, err := abi.EncodeResponse(abi.Response{Status: w.status, Headers: w.frozen, Body: w.body})
	if err != nil {
		return err
	}
	n, err := out.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

type responseWriter struct {
	header    http.Header
	frozen    []abi.Header
	status    int
	committed bool
	body      []byte
	err       error
}

func (w *responseWriter) Header() http.Header { return w.header }
func (w *responseWriter) WriteHeader(status int) {
	if w.committed {
		return
	}
	w.committed = true
	w.status = status
	if status < 200 || status > 599 {
		w.err = abi.ErrMalformed
		return
	}
	w.frozen, w.err = abi.FromHTTP(w.header)
}
func (w *responseWriter) Write(b []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	if (w.status == 204 || w.status == 205 || w.status == 304) && len(b) > 0 {
		w.err = abi.ErrMalformed
		return 0, w.err
	}
	if len(b) > abi.MaxBodyBytes-len(w.body) {
		w.err = abi.ErrLimit
		return 0, w.err
	}
	if len(b) > 0 && w.body == nil {
		w.body = make([]byte, 0, abi.MaxBodyBytes)
	}
	w.body = append(w.body, b...)
	return len(b), nil
}
