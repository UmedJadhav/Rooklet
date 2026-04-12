package blob

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"strings"
	"testing"
)

func TestReplicaTLSRequiresVerifiedMutualAuthentication(t *testing.T) {
	token := strings.Repeat("x", 32)
	valid := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: x509.NewCertPool(), Certificates: []tls.Certificate{{}}}
	for _, test := range []struct {
		name, url string
		config    *tls.Config
	}{
		{"plaintext", "http://replica", valid},
		{"absent", "https://replica", nil},
		{"unverified", "https://replica", &tls.Config{InsecureSkipVerify: true}},
		{"no-client", "https://replica", &tls.Config{RootCAs: x509.NewCertPool()}},
		{"no-authority", "https://replica", &tls.Config{Certificates: []tls.Certificate{{}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewTLSClient(test.url, token, test.config); err == nil {
				t.Fatal("incomplete authentication accepted")
			}
		})
	}
	client, err := NewTLSClient("https://replica", token, valid)
	if err != nil {
		t.Fatal(err)
	}
	defer client.http.CloseIdleConnections()
	valid.ServerName = "mutated"
	transport := client.http.Transport.(*http.Transport)
	if transport.TLSClientConfig.ServerName != "" {
		t.Fatal("caller mutated transport config")
	}
}
