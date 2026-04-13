package identity

import (
	"context"
	"testing"
)

func TestConfiguredMockIdentity(t *testing.T) {
	const token = "local-demonstration-token-at-least-32-bytes"
	p, e := NewMockProvider(`{"` + token + `":"owner"}`)
	if e != nil {
		t.Fatal(e)
	}
	if sub, e := p.Subject(context.Background(), token); e != nil || sub != "owner" {
		t.Fatal("configured credential rejected")
	}
	if _, e = p.Subject(context.Background(), token+"wrong"); e != ErrDenied {
		t.Fatal("unknown credential accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = p.Subject(ctx, token); e != ErrDenied {
		t.Fatal("cancelled identity accepted")
	}
	for _, s := range []string{"", `{}`, `null`, `{"short":"owner"}`, `{"` + token + `":""}`} {
		if _, e = NewMockProvider(s); e == nil {
			t.Fatal("invalid mock configuration")
		}
	}
}
