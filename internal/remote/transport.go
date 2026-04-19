// Package remote implements Rooklet's explicit, non-replaying cluster protocol.
// The guest ABI has no dependency on this package or actor identities.
package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

const Version = 1
const MaxFrame = 16 << 20

var ErrProtocol = errors.New("remote_protocol_invalid")
var ErrUnavailable = errors.New("capacity_unavailable")
var ErrStale = errors.New("stale_assignment")
var ErrUnknown = errors.New("execution_outcome_unknown")

// WriteFrame handles short writes; the length is checked before any network IO.
func WriteFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) == 0 || len(b) > MaxFrame {
		return ErrProtocol
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(b)))
	for _, part := range [][]byte{header[:], b} {
		for len(part) > 0 {
			n, e := w.Write(part)
			if e != nil {
				return e
			}
			if n == 0 {
				return io.ErrShortWrite
			}
			part = part[n:]
		}
	}
	return nil
}
func ReadFrame(r io.Reader, v any) error {
	var header [4]byte
	if _, e := io.ReadFull(r, header[:]); e != nil {
		return e
	}
	n := binary.BigEndian.Uint32(header[:])
	if n == 0 || n > MaxFrame {
		return ErrProtocol
	}
	b := make([]byte, int(n))
	if _, e := io.ReadFull(r, b); e != nil {
		return e
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return ErrProtocol
	}
	if d.Decode(new(any)) != io.EOF {
		return ErrProtocol
	}
	return nil
}

// TLSConfig uses verified certificates in both directions. Identity authorization
// is separately pinned to a DNS SAN by the server and to ServerName by the client.
func TLSConfig(certFile, keyFile, caFile, serverName string, server bool) (*tls.Config, error) {
	cert, e := tls.LoadX509KeyPair(certFile, keyFile)
	if e != nil {
		return nil, e
	}
	b, e := os.ReadFile(caFile)
	if e != nil {
		return nil, e
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b) {
		return nil, ErrProtocol
	}
	c := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: roots, ClientCAs: roots, ServerName: serverName}
	if server {
		c.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return c, nil
}

type Server struct {
	TLS            *tls.Config
	Peer           string
	MaxConnections int
	Timeout        time.Duration
	Handle         func(context.Context, net.Conn)
}

// Serve has no per-accepted-connection waiting queue. Handshakes, partial frames,
// handlers and writes all consume a slot until actual cleanup, even on cancel.
func (s Server) Serve(ctx context.Context, l net.Listener) error {
	if s.TLS == nil || s.TLS.MinVersion < tls.VersionTLS13 || s.TLS.ClientAuth != tls.RequireAndVerifyClientCert || s.Peer == "" || s.MaxConnections < 1 || s.MaxConnections > 128 || s.Timeout <= 0 || s.Timeout > time.Minute || s.Handle == nil {
		return ErrProtocol
	}
	slots := make(chan struct{}, s.MaxConnections)
	var wg sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	defer wg.Wait()
	for {
		raw, e := l.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		select {
		case slots <- struct{}{}:
		default:
			raw.Close()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer raw.Close()
			raw.SetDeadline(time.Now().Add(s.Timeout))
			c := tls.Server(raw, s.TLS)
			connectionCtx, cancel := context.WithTimeout(ctx, s.Timeout)
			defer cancel()
			detach := context.AfterFunc(connectionCtx, func() { raw.Close() })
			defer detach()
			if c.HandshakeContext(connectionCtx) != nil {
				return
			}
			state := c.ConnectionState()
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 || state.PeerCertificates[0].VerifyHostname(s.Peer) != nil {
				return
			}
			s.Handle(connectionCtx, c)
		}()
	}
}

type Client struct {
	Address string
	TLS     *tls.Config
	Timeout time.Duration
}

func (c Client) dial(ctx context.Context) (net.Conn, error) {
	if c.TLS == nil || c.TLS.MinVersion < tls.VersionTLS13 || c.TLS.InsecureSkipVerify || c.TLS.ServerName == "" || c.Timeout <= 0 || c.Timeout > time.Minute {
		return nil, ErrProtocol
	}
	d := tls.Dialer{Config: c.TLS, NetDialer: &net.Dialer{Timeout: c.Timeout}}
	conn, e := d.DialContext(ctx, "tcp", c.Address)
	if e != nil {
		return nil, e
	}
	deadline := time.Now().Add(c.Timeout)
	if v, ok := ctx.Deadline(); ok && v.Before(deadline) {
		deadline = v
	}
	conn.SetDeadline(deadline)
	return conn, nil
}

// Exchange opens a fresh authenticated connection. It never retries a request.
func (c Client) Exchange(ctx context.Context, request any, receive func(net.Conn) error) error {
	conn, e := c.dial(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if e = WriteFrame(conn, request); e != nil {
		return e
	}
	return receive(conn)
}
