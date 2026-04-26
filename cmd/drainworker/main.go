// drainworker is an operator's bounded authenticated drain request. It does not
// terminate the worker or retry any customer invocation.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"rooklet.local/rooklet/internal/clusterapp"
	"rooklet.local/rooklet/internal/remote"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "drain failed")
		os.Exit(1)
	}
}
func run() error {
	path := flag.String("config", "", "private gateway configuration")
	id := flag.String("worker", "", "configured worker ID")
	flag.Parse()
	b, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	if len(b) > 64<<10 {
		return remote.ErrProtocol
	}
	var c clusterapp.Config
	if err = json.Unmarshal(b, &c); err != nil {
		return err
	}
	for _, w := range c.Workers {
		if w.ID != *id {
			continue
		}
		tls, err := remote.TLSConfig(c.Cert, c.Key, c.CA, w.ServerName, false)
		if err != nil {
			return err
		}
		client := remote.Client{Address: w.Address, TLS: tls, Timeout: time.Second}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var reply remote.Reply
		if err = client.Exchange(ctx, remote.Request{Version: remote.Version, Operation: "heartbeat"}, func(conn net.Conn) error { return remote.ReadFrame(conn, &reply) }); err != nil {
			return err
		}
		if reply.Heartbeat == nil {
			return remote.ErrProtocol
		}
		epoch := reply.Heartbeat.Epoch
		if err = client.Exchange(ctx, remote.Request{Version: remote.Version, Operation: "drain", Epoch: epoch}, func(conn net.Conn) error { return remote.ReadFrame(conn, &reply) }); err != nil {
			return err
		}
		if reply.Heartbeat == nil || !reply.Heartbeat.Draining {
			return remote.ErrProtocol
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			Worker   string
			Epoch    uint64
			Draining bool
		}{w.ID, epoch, true})
	}
	return remote.ErrProtocol
}
