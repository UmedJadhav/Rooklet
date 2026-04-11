package gateway

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
)

type smallBufferListener struct{ net.Listener }

func (l smallBufferListener) Accept() (net.Conn, error) {
	c, e := l.Listener.Accept()
	if e == nil {
		_ = c.(*net.TCPConn).SetWriteBuffer(1024)
	}
	return c, e
}
func socketServer(t *testing.T, s *Service) (string, *http.Server) {
	t.Helper()
	raw, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	l, e := LimitListener(smallBufferListener{raw}, 8)
	if e != nil {
		t.Fatal(e)
	}
	server := s.HTTPServer()
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	t.Cleanup(func() { server.Close(); <-done })
	return raw.Addr().String(), server
}
func TestSlowUploadDeadlineAndDisconnect(t *testing.T) {
	c := DefaultConfig()
	c.RequestTimeout = 150 * time.Millisecond
	c.CleanupReserve = 20 * time.Millisecond
	s := newService(t, c, &fakeRunner{call: echo})
	addr, _ := socketServer(t, s)
	conn, e := net.Dial("tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	fmt.Fprint(conn, "POST /invoke HTTP/1.1\r\nHost: local\r\nContent-Length: 100\r\n\r\nx")
	response, e := http.ReadResponse(bufio.NewReader(conn), nil)
	if e != nil {
		t.Fatal(e)
	}
	response.Body.Close()
	if response.StatusCode != 504 {
		t.Fatal(response.StatusCode)
	}
	waitFor(t, func() bool { return s.Snapshot().Active == 0 })
	started, cancelled := make(chan struct{}), make(chan struct{})
	other := newService(t, DefaultConfig(), &fakeRunner{call: func(ctx context.Context, _ abi.Request) (engine.FunctionResult, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return engine.FunctionResult{}, ctx.Err()
	}})
	addr, _ = socketServer(t, other)
	conn2, e := net.Dial("tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	fmt.Fprint(conn2, "POST /invoke HTTP/1.1\r\nHost: local\r\nContent-Length: 0\r\n\r\n")
	<-started
	conn2.Close()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("disconnect did not cancel")
	}
	waitFor(t, func() bool { return other.Snapshot().Active == 0 })
	if other.Snapshot().Cancelled != 1 {
		t.Fatal(other.Snapshot())
	}
}
func TestSlowResponseReaderBounded(t *testing.T) {
	c := DefaultConfig()
	c.RequestTimeout = 200 * time.Millisecond
	c.CleanupReserve = 20 * time.Millisecond
	s := newService(t, c, &fakeRunner{call: func(context.Context, abi.Request) (engine.FunctionResult, error) {
		return engine.FunctionResult{Response: abi.Response{Status: 200, Body: bytes.Repeat([]byte("x"), abi.MaxBodyBytes)}}, nil
	}})
	addr, _ := socketServer(t, s)
	conn, e := net.Dial("tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	conn.(*net.TCPConn).SetReadBuffer(1024)
	fmt.Fprint(conn, "POST /invoke HTTP/1.1\r\nHost: local\r\nContent-Length: 0\r\n\r\n")
	waitFor(t, func() bool { return s.Snapshot().Admitted == 1 })
	waitFor(t, func() bool { return s.Snapshot().Active == 0 })
	if st := s.Snapshot(); st.Completed != 0 || st.TimedOut+st.Failed+st.Cancelled != 1 {
		t.Fatal("slow writer not retired", st)
	}
}
func TestSourceBuiltFunctionHTTP(t *testing.T) {
	data, err := os.ReadFile("../../artifacts/function.wasm")
	if err != nil {
		t.Fatal("run make fixture:", err)
	}
	c := engine.DefaultConfig()
	c.CompileTimeout = 30 * time.Second
	c.InvokeTimeout = 30 * time.Second // test-only race allowance
	e, err := engine.New(c)
	if err != nil {
		t.Fatal(err)
	}
	a, err := engine.NewArtifact(data, c.MaxArtifactBytes)
	if err != nil {
		t.Fatal(err)
	}
	config := DefaultConfig()
	config.RequestTimeout = 45 * time.Second
	s, err := New(config, &LocalRunner{Engine: e, Artifact: a})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	for i := 0; i < 2; i++ {
		w := invoke(s, "fresh guest body")
		if w.Code != 201 || w.Body.String() != "fresh guest body" || w.Header().Get("X-Calls") != "1" || len(w.Header().Values("Set-Cookie")) != 2 {
			t.Fatal(w.Code, w.Body.String(), w.Header())
		}
	}
	st := s.Snapshot()
	if st.CompileCount != 1 || st.Engine.ActivePrograms != 0 || st.Engine.ActiveInstances != 0 {
		t.Fatal(st)
	}
}
func TestConnectionLimitAndClose(t *testing.T) {
	raw, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	l, _ := LimitListener(raw, 1)
	client, e := net.Dial("tcp", raw.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	first, e := l.Accept()
	if e != nil {
		t.Fatal(e)
	}
	defer first.Close()
	done := make(chan error, 1)
	go func() { _, e := l.Accept(); done <- e }()
	l.Close()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("accept succeeded after close")
		}
	case <-time.After(time.Second):
		t.Fatal("accept leaked")
	}
}
