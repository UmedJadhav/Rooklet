package secrets

import (
	"context"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/smithy-go"
	"os"
	"testing"
	"time"
)

func TestManagedKMSIntegration(t *testing.T) {
	if os.Getenv("ROOKLET_APPROVED_KMS_TEST") != "1" {
		t.Skip("requires approved existing managed KMS key/profile and bounded-call authorization")
	}
	s, e := NewAWS(context.Background(), os.Getenv("ROOKLET_KMS_REGION"), os.Getenv("ROOKLET_KMS_PROFILE"), os.Getenv("ROOKLET_KMS_KEY"))
	if e != nil {
		t.Fatal(e)
	}
	b := Binding{Tenant: "integration-a", Project: "p", Version: "v1", Name: "SECRET_TEST"}
	cipher, e := s.Encrypt(context.Background(), b, []byte("non-sensitive-integration-sentinel"))
	if e != nil {
		t.Fatal(e)
	}
	plain, e := s.Decrypt(context.Background(), b, cipher)
	if e != nil || string(plain) != "non-sensitive-integration-sentinel" {
		t.Fatal("round trip", e)
	}
	clear(plain)
	b.Tenant = "integration-b"
	// The third and final call observes the maintained SDK's typed outcome.
	// Public Decrypt intentionally sanitizes this distinction away.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, e := s.client.Decrypt(ctx, &kms.DecryptInput{KeyId: aws.String(s.key), EncryptionContext: b.Context(), CiphertextBlob: cipher})
	if out != nil {
		clear(out.Plaintext)
	}
	if !isInvalidCiphertext(e) {
		t.Fatal("wrong-context call did not return provider InvalidCiphertextException; outage/permission errors do not prove context rejection")
	}
	t.Log("actual managed-KMS encrypted/decrypted; wrong tenant context returned InvalidCiphertextException; no key provisioned")
}

func isInvalidCiphertext(err error) bool {
	var rejected *types.InvalidCiphertextException
	return errors.As(err, &rejected)
}
func TestWrongContextOracle(t *testing.T) {
	for _, err := range []error{nil, context.DeadlineExceeded, ErrUnavailable, errors.New("transport failure"), &types.NotFoundException{}, &smithy.GenericAPIError{Code: "AccessDeniedException"}} {
		if isInvalidCiphertext(err) {
			t.Fatal("non-context error counted as rejection")
		}
	}
	if !isInvalidCiphertext(fmt.Errorf("wrapped: %w", &types.InvalidCiphertextException{})) {
		t.Fatal("typed provider rejection lost")
	}
}
