package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

type Request struct {
	Reserve *Meta
	Event   *Event
}

// Client uses the existing mutually authenticated worker/control transport.
type Client struct {
	HTTP       *http.Client
	URL, Token string
}

func (c Client) send(ctx context.Context, v Request) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	r, e := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(b))
	if e != nil {
		return e
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	r.Header.Set("Content-Type", "application/json")
	res, e := c.HTTP.Do(r)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode != 200 {
		return fmt.Errorf("usage authority HTTP %d", res.StatusCode)
	}
	return nil
}
func (c Client) Reserve(ctx context.Context, m Meta) error { return c.send(ctx, Request{Reserve: &m}) }
func (c Client) Flush(ctx context.Context, s *Store) error {
	events, e := s.Pending(ctx)
	if e != nil {
		return e
	}
	for _, event := range events {
		if e = c.send(ctx, Request{Event: &event}); e != nil {
			return e
		}
		if e = s.Ack(ctx, event.ID); e != nil {
			return e
		}
	}
	return nil
}
