// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package registryauth verifies credentials against the Distribution v2 API.
package registryauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/registryhost"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// Verify checks registry authentication without asking for any repository permissions.
func Verify(ctx context.Context, host, username, secret string) error {
	registry, err := registryhost.Parse(host)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "registry host is invalid",
			Hint: "provide an explicit registry host", Cause: err, CauseSensitive: true}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := verify(ctx, registry, username, secret); err != nil {
		return loginError(registry.Name(), err)
	}
	return nil
}

func verify(ctx context.Context, registry name.Registry, username, secret string) error {
	loopback, err := registryhost.Loopback(registry.Name())
	if err != nil {
		return err
	}
	var wire loginTransport
	if loopback {
		wire.httpHost = registry.Name()
	}
	probe := wire
	probe.challengeHost = registry.Name()
	challenge, err := transport.Ping(ctx, registry, probe)
	if err != nil {
		return err
	}
	scheme := "https"
	if challenge.Insecure {
		scheme = "http"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+registry.Name()+"/v2/", nil)
	if err != nil {
		return err
	}
	switch strings.ToLower(challenge.Scheme) {
	case "basic":
		req.SetBasicAuth(username, secret)
	case "bearer":
		token, err := transport.Exchange(ctx, registry, &authn.Basic{Username: username, Password: secret}, wire, nil, challenge)
		if err != nil {
			return err
		}
		value := token.AccessToken
		if value == "" {
			value = token.Token
		}
		req.Header.Set("Authorization", "Bearer "+value)
	}
	client := http.Client{Transport: wire, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		// An authenticated probe must succeed at the registry's own origin.
		if len(via) >= 10 || next.URL.Host != req.URL.Host || next.URL.Scheme != req.URL.Scheme {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	return errors.Join(transport.CheckError(response, http.StatusOK), response.Body.Close())
}

// Apply the same transport policy to pings, token exchanges, and redirects.
// Plain HTTP is available only at the explicitly requested loopback registry.
type loginTransport struct {
	httpHost      string
	challengeHost string
}

var errChallengeHost = errors.New("authentication challenge must come from the requested registry")

func (t loginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Only the selected registry may designate an external token issuer.
	if t.challengeHost != "" && req.URL.Host != t.challengeHost {
		return nil, errChallengeHost
	}
	if req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && req.URL.Host == t.httpHost) {
		return nil, errors.New("registry authentication requires HTTPS outside the loopback registry")
	}
	return http.DefaultTransport.RoundTrip(req)
}

func loginError(host string, err error) error {
	d := &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "registry login could not be verified",
		Fields: []diagnostic.Field{{Label: "registry", Value: host}},
		Hint:   "check the registry address, connectivity, and TLS configuration", Cause: err, CauseSensitive: true,
	}
	var response *transport.Error
	if errors.As(err, &response) {
		d.Fields = append(d.Fields, diagnostic.Field{Label: "registry response", Value: fmt.Sprintf("HTTP %d", response.StatusCode)})
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			d.Code, d.Summary, d.Hint = diagnostic.CodePermission, "registry login was rejected", "verify the registry username and token or password"
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		d.Code, d.Summary = diagnostic.CodeTimeout, "registry login timed out"
	}
	return d
}
