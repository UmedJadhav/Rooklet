package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// Mock is a local symmetric-key demonstration, not a managed key service.
// The operator owns persistence of the supplied key. A changed key has a different
// reference and cannot silently decrypt or rebind an existing metadata store.
type Mock struct {
	aead      cipher.AEAD
	reference string
}

func NewMock(key []byte) (*Mock, error) {
	if len(key) != 32 {
		return nil, ErrUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnavailable
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &Mock{aead: aead, reference: fmt.Sprintf("local-mock-aesgcm-v1:%x", sha256.Sum256(key))}, nil
}
func (m *Mock) Reference() string { return m.reference }
func (m *Mock) Encrypt(ctx context.Context, b Binding, plain []byte) ([]byte, error) {
	if ctx.Err() != nil || len(plain) < 1 || len(plain) > 4096 {
		return nil, ErrUnavailable
	}
	associated, _ := json.Marshal(b.Context())
	return m.aead.Seal(nil, nil, plain, associated), nil
}
func (m *Mock) Decrypt(ctx context.Context, b Binding, encrypted []byte) ([]byte, error) {
	if ctx.Err() != nil || len(encrypted) < m.aead.Overhead()+1 || len(encrypted) > 4096+m.aead.Overhead() {
		return nil, ErrUnavailable
	}
	associated, _ := json.Marshal(b.Context())
	plain, err := m.aead.Open(nil, nil, encrypted, associated)
	if err != nil {
		return nil, ErrUnavailable
	}
	return plain, nil
}
