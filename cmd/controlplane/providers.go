package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"rooklet.local/rooklet/internal/identity"
	"rooklet.local/rooklet/internal/secrets"
)

type providerMode struct {
	TLSCert, TLSKey, WorkerCA, IdentityDB, Executor, ExecutorGroup         string
	LocalMock, Development                                                 bool
	Address, Objects, Issuer, Introspection, KMSKey, KMSRegion, KMSProfile string
	MockIdentities, MockKey                                                string
}

func selectProviders(c providerMode) (identity.Authenticator, secrets.Service, error) {
	invalid := fmt.Errorf("invalid provider mode: local mocks require explicit loopback TLS mode and separate mock settings")
	if !c.Development && (c.TLSCert == "" || c.TLSKey == "" || c.WorkerCA == "" || c.IdentityDB == "" || c.Executor == "" || c.ExecutorGroup == "") {
		return nil, nil, invalid
	}

	if c.LocalMock {
		host, _, err := net.SplitHostPort(c.Address)
		objectURL, objectErr := url.Parse(c.Objects)
		if c.Development || err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || objectErr != nil || (objectURL.Scheme != "http" && objectURL.Scheme != "https") || net.ParseIP(objectURL.Hostname()) == nil || !net.ParseIP(objectURL.Hostname()).IsLoopback() || c.Issuer != "" || c.Introspection != "" || c.KMSKey != "" || c.KMSRegion != "" || c.KMSProfile != "" || len(c.MockKey) != 64 {
			return nil, nil, invalid
		}
		provider, err := identity.NewMockProvider(c.MockIdentities)
		if err != nil {
			return nil, nil, invalid
		}
		key, err := hex.DecodeString(c.MockKey)
		if err != nil {
			return nil, nil, invalid
		}
		defer clear(key)
		keys, err := secrets.NewMock(key)
		if err != nil {
			return nil, nil, invalid
		}
		return provider, keys, nil
	}
	if c.MockIdentities != "" || c.MockKey != "" || c.Issuer == identity.MockIssuer {
		return nil, nil, invalid
	}
	if c.Development {
		return nil, nil, nil
	}
	if c.Issuer == "" || c.Introspection == "" {
		return nil, nil, invalid
	}
	provider := &identity.Provider{Endpoint: c.Introspection, Issuer: c.Issuer, ClientID: os.Getenv("ROOKLET_IDP_CLIENT"), ClientSecret: os.Getenv("ROOKLET_IDP_SECRET"), Client: http.DefaultClient}
	var keys secrets.Service
	if c.KMSKey != "" {
		var err error
		keys, err = secrets.NewAWS(context.Background(), c.KMSRegion, c.KMSProfile, c.KMSKey)
		if err != nil {
			return nil, nil, err
		}
	}
	return provider, keys, nil
}
