package secrets

import (
	"bytes"
	"context"
	"testing"
)

func TestMockBindingAndKeyLifetime(t *testing.T) {
	ctx := context.Background()
	key := bytes.Repeat([]byte{7}, 32)
	m, e := NewMock(key)
	if e != nil {
		t.Fatal(e)
	}
	binding := Binding{"a", "p", "v", "SECRET_TEST"}
	plain := []byte("local-only-sentinel")
	cipher, e := m.Encrypt(ctx, binding, plain)
	if e != nil || bytes.Contains(cipher, plain) {
		t.Fatal("encrypt", e)
	}
	restart, _ := NewMock(key)
	out, e := restart.Decrypt(ctx, binding, cipher)
	if e != nil || !bytes.Equal(out, plain) || restart.Reference() != m.Reference() {
		t.Fatal("restart", e)
	}
	for _, b := range []Binding{{"b", "p", "v", "SECRET_TEST"}, {"a", "other", "v", "SECRET_TEST"}, {"a", "p", "v2", "SECRET_TEST"}, {"a", "p", "v", "SECRET_OTHER"}} {
		if _, e = m.Decrypt(ctx, b, cipher); e == nil {
			t.Fatal("binding accepted")
		}
	}
	cipher[0] ^= 1
	if _, e = m.Decrypt(ctx, binding, cipher); e == nil {
		t.Fatal("tamper accepted")
	}
	other, _ := NewMock(bytes.Repeat([]byte{8}, 32))
	if other.Reference() == m.Reference() {
		t.Fatal("key identity unchanged")
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = m.Encrypt(cancelCtx, binding, plain); e == nil {
		t.Fatal("cancel ignored")
	}
	if _, e = NewMock(nil); e == nil {
		t.Fatal("implicit key")
	}
}
