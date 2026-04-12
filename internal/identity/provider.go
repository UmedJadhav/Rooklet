package identity

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Authenticator supplies a verified provider subject, never tenant membership.
type Authenticator interface {
	Subject(context.Context, string) (string, error)
	IssuerID() string
}

func (p *Provider) IssuerID() string { return p.Issuer }

// Provider delegates access-token validation to Keycloak's maintained OIDC
// introspection endpoint. No local passwords, JWT parser, or signature code.
// The configured client must have audience 'rooklet-management' in its tokens.
type Provider struct {
	Endpoint, Issuer, ClientID, ClientSecret string
	Client                                   *http.Client
}

func (p *Provider) Subject(ctx context.Context, token string) (string, error) {
	u, e := url.Parse(p.Endpoint)
	if e != nil || u.Scheme != "https" || u.Host == "" || p.Client == nil || p.Issuer == "" || len(token) > 16384 || token == "" {
		return "", ErrDenied
	}
	form := url.Values{"token": {token}, "token_type_hint": {"access_token"}}
	r, e := http.NewRequestWithContext(ctx, "POST", p.Endpoint, strings.NewReader(form.Encode()))
	if e != nil {
		return "", ErrDenied
	}
	r.SetBasicAuth(p.ClientID, p.ClientSecret)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Bound dependency latency even when the caller forgot a deadline. Redirects
	// are rejected so provider credentials cannot migrate to another origin.
	client := *p.Client
	client.Timeout = 3 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, e := client.Do(r)
	if e != nil {
		return "", ErrDenied
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return "", ErrDenied
	}
	data, e := io.ReadAll(io.LimitReader(response.Body, 65537))
	if e != nil || len(data) > 65536 {
		return "", ErrDenied
	}
	var out struct {
		Active   bool            `json:"active"`
		Subject  string          `json:"sub"`
		Issuer   string          `json:"iss"`
		Audience json.RawMessage `json:"aud"`
		Expires  int64           `json:"exp"`
	}
	if json.Unmarshal(data, &out) != nil || !out.Active || out.Subject == "" || len(out.Subject) > 512 || out.Issuer != p.Issuer || out.Expires <= time.Now().Unix() {
		return "", ErrDenied
	}
	var audiences []string
	var one string
	if json.Unmarshal(out.Audience, &one) == nil {
		audiences = []string{one}
	} else if json.Unmarshal(out.Audience, &audiences) != nil {
		return "", ErrDenied
	}
	for _, a := range audiences {
		if a == "rooklet-management" {
			return out.Subject, nil
		}
	}
	return "", ErrDenied
}
