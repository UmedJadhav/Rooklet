package main

import (
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/secrets"
	"strings"
	"testing"
)

func TestLocalMockRequiresExplicitBoundedMode(t *testing.T) {
	base := providerMode{LocalMock: true, Address: "127.0.0.1:8090", Objects: "http://127.0.0.1:8091", MockKey: strings.Repeat("07", 32), MockIdentities: `{"local-demonstration-token-at-least-32-bytes":"owner"}`, TLSCert: "cert", TLSKey: "key", WorkerCA: "ca", IdentityDB: "id", Executor: "executor", ExecutorGroup: "group"}
	p, k, e := selectProviders(base)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := p.(*identity.MockProvider); !ok {
		t.Fatal("not explicit mock")
	}
	if _, ok := k.(*secrets.Mock); !ok {
		t.Fatal("not mock key")
	}
	for _, change := range []func(*providerMode){func(c *providerMode) { c.LocalMock = false }, func(c *providerMode) { c.Development = true }, func(c *providerMode) { c.Address = "0.0.0.0:8090" }, func(c *providerMode) { c.Objects = "https://remote.example" }, func(c *providerMode) { c.Issuer = "https://real.example" }, func(c *providerMode) { c.KMSKey = "real-key" }, func(c *providerMode) { c.TLSCert = "" }, func(c *providerMode) { c.TLSKey = "" }, func(c *providerMode) { c.WorkerCA = "" }, func(c *providerMode) { c.Executor = "" }, func(c *providerMode) { c.MockKey = "" }} {
		c := base
		change(&c)
		if _, _, e = selectProviders(c); e == nil {
			t.Fatal("unsafe/mixed mode accepted", c.LocalMock, c.Development)
		}
	}
	real := base
	real.LocalMock = false
	real.MockKey = ""
	real.MockIdentities = ""
	real.Issuer = "https://real.example"
	real.Introspection = "https://real.example/introspect"
	p, k, e = selectProviders(real)
	if e != nil || k != nil {
		t.Fatal("real selection", e)
	}
	if _, ok := p.(*identity.Provider); !ok {
		t.Fatal("real mode fell back")
	}
}
