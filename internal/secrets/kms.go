// Package secrets provides the managed-service adapter and an explicitly selected
// local demonstration mock. Real-service failures never fall back to the mock.
package secrets

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"net/http"
	"strings"
	"time"
)

var ErrUnavailable = errors.New("key_service_unavailable")

type Binding struct{ Tenant, Project, Version, Name string }

func (b Binding) Context() map[string]string {
	return map[string]string{"tenant": b.Tenant, "project": b.Project, "version": b.Version, "name": b.Name, "purpose": "rooklet-secret-v1"}
}

type Service interface {
	Reference() string
	Encrypt(context.Context, Binding, []byte) ([]byte, error)
	Decrypt(context.Context, Binding, []byte) ([]byte, error)
}
type AWS struct {
	client *kms.Client
	key    string
}

// NewAWS uses the maintained SDK's credential chain and provider endpoint. It
// requires an explicit immutable key ARN; aliases and arbitrary endpoints are
// rejected. Calling this does not provision keys. Real calls require approval.
func NewAWS(ctx context.Context, region, profile, key string) (*AWS, error) {
	if region == "" || !strings.HasPrefix(key, "arn:aws:kms:") || !strings.Contains(key, ":key/") {
		return nil, ErrUnavailable
	}
	cfg, e := config.LoadDefaultConfig(ctx, config.WithRegion(region), config.WithSharedConfigProfile(profile), config.WithHTTPClient(&http.Client{Timeout: 3 * time.Second}), config.WithRetryMaxAttempts(1))
	if e != nil {
		return nil, ErrUnavailable
	}
	return &AWS{client: kms.NewFromConfig(cfg, func(o *kms.Options) { o.EndpointResolverV2 = kms.NewDefaultEndpointResolverV2(); o.BaseEndpoint = nil }), key: key}, nil
}
func (s *AWS) Encrypt(ctx context.Context, b Binding, plain []byte) ([]byte, error) {
	if len(plain) < 1 || len(plain) > 4096 {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, e := s.client.Encrypt(ctx, &kms.EncryptInput{KeyId: aws.String(s.key), EncryptionContext: b.Context(), Plaintext: plain})
	if e != nil || out == nil || aws.ToString(out.KeyId) != s.key || len(out.CiphertextBlob) > 16384 {
		return nil, ErrUnavailable
	}
	return out.CiphertextBlob, nil
}
func (s *AWS) Decrypt(ctx context.Context, b Binding, cipher []byte) ([]byte, error) {
	if len(cipher) < 1 || len(cipher) > 16384 {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, e := s.client.Decrypt(ctx, &kms.DecryptInput{KeyId: aws.String(s.key), EncryptionContext: b.Context(), CiphertextBlob: cipher})
	if e != nil || out == nil || aws.ToString(out.KeyId) != s.key || len(out.Plaintext) > 4096 {
		return nil, ErrUnavailable
	}
	return out.Plaintext, nil
}

func (s *AWS) Reference() string { return s.key }
