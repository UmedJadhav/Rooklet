package gateway

import (
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"rooklet.local/rooklet/abi"
)

func (s *Service) HTTPServer() *http.Server {
	return &http.Server{Handler: s, ReadHeaderTimeout: time.Second, ReadTimeout: s.config.RequestTimeout, WriteTimeout: s.config.RequestTimeout, IdleTimeout: 5 * time.Second, MaxHeaderBytes: abi.MaxHeaderBytes}
}

// LimitListener caps accepted TCP connections (and thus HTTP/1 connection
// goroutines). Excess connections wait in the OS backlog, outside Go admission.
// It is deliberately not a TLS/HTTP2 multiplexing policy.
func LimitListener(l net.Listener, max int) (net.Listener, error) {
	if max < 1 || max > 4096 {
		return nil, errors.New("invalid connection limit")
	}
	return &limitedListener{Listener: l, slots: make(chan struct{}, max), done: make(chan struct{})}, nil
}

type limitedListener struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	once  sync.Once
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.slots }}, nil
}
func (l *limitedListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error { err := c.Conn.Close(); c.once.Do(c.release); return err }
