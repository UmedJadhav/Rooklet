package identity

import (
	"context"
	"crypto/sha256"
	"encoding/json"
)

const MockIssuer = "https://rooklet-local-mock.invalid"

// MockProvider is explicitly configured local demonstration identity, not an
// OIDC service. Only hashes of its at-most-16 configured credentials are retained.
type MockProvider struct{ subjects map[[32]byte]string }

func NewMockProvider(configuration string) (*MockProvider, error) {
	if len(configuration) == 0 || len(configuration) > 16384 {
		return nil, ErrDenied
	}
	var entries map[string]string
	if json.Unmarshal([]byte(configuration), &entries) != nil || len(entries) == 0 || len(entries) > 16 {
		return nil, ErrDenied
	}
	p := &MockProvider{subjects: make(map[[32]byte]string, len(entries))}
	for token, subject := range entries {
		if len(token) < 32 || len(token) > 512 || len(subject) == 0 || len(subject) > 512 {
			return nil, ErrDenied
		}
		p.subjects[sha256.Sum256([]byte(token))] = subject
	}
	return p, nil
}
func (*MockProvider) IssuerID() string { return MockIssuer }
func (p *MockProvider) Subject(ctx context.Context, token string) (string, error) {
	if ctx.Err() != nil || len(token) < 32 || len(token) > 512 {
		return "", ErrDenied
	}
	subject, ok := p.subjects[sha256.Sum256([]byte(token))]
	if !ok {
		return "", ErrDenied
	}
	return subject, nil
}
