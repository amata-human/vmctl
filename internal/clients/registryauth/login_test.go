// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package registryauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func TestVerifyRegistryChallenge(t *testing.T) {
	const password = "private-password"
	const token = "private-token"
	for _, tt := range []struct {
		name        string
		scheme      string
		credentials bool
		valid       bool
	}{
		{"open registry", "", false, true},
		{"basic", "Basic", true, true},
		{"rejected basic", "Basic", false, false},
		{"bearer", "Bearer", true, true},
		{"rejected bearer credentials", "Bearer", false, false},
		{"rejected bearer token", "Bearer", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var authenticated atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					user, pass, ok := r.BasicAuth()
					if !ok || user != "alice" || pass != password || !tt.credentials {
						http.Error(w, password, http.StatusUnauthorized)
						return
					}
					if r.URL.Query().Get("scope") != "" {
						t.Error("login requested repository permissions")
					}
					if _, err := fmt.Fprint(w, `{"access_token":"`+token+`"}`); err != nil {
						t.Error(err)
					}
				case "/v2/":
					switch tt.scheme {
					case "":
						if r.Header.Get("Authorization") != "" {
							t.Error("sent credentials to an unchallenged endpoint")
						}
						return
					case "Basic":
						user, pass, ok := r.BasicAuth()
						if ok && user == "alice" && pass == password && tt.credentials {
							authenticated.Store(true)
							return
						}
						w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
					case "Bearer":
						if r.Header.Get("Authorization") == "Bearer "+token && tt.valid {
							authenticated.Store(true)
							return
						}
						w.Header().Set("WWW-Authenticate", `Bearer realm="http://`+r.Host+`/token",service="registry"`)
					}
					http.Error(w, password, http.StatusUnauthorized)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			host := server.Listener.Addr().String()
			err := Verify(t.Context(), host, "alice", password)
			if tt.valid {
				if err != nil {
					t.Fatal(err)
				}
				if tt.scheme != "" && !authenticated.Load() {
					t.Fatal("login succeeded without an authenticated registry request")
				}
				return
			}
			want := "registry login was rejected\n  registry: " + host + "\n  registry response: HTTP 401\n  hint: verify the registry username and token or password"
			var cause *transport.Error
			if err == nil || err.Error() != want || !errors.As(err, &cause) || !diagnostic.IsCode(err, diagnostic.CodePermission) {
				t.Fatalf("Verify() = %v, want %q with the wrapped registry rejection", err, want)
			}
		})
	}
}

func TestVerifyUnavailableRegistry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "sensitive-body", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	host := server.Listener.Addr().String()
	err := Verify(t.Context(), host, "alice", "secret")
	want := "registry login could not be verified\n  registry: " + host + "\n  registry response: HTTP 503\n  hint: check the registry address, connectivity, and TLS configuration"
	if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("Verify() = %v, want %q", err, want)
	}
}

func TestLoginTransportRestrictsPlainHTTPToSelectedRegistry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("contacted a different origin over plain HTTP")
	}))
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, selected := range []string{"", "localhost:5000"} {
		if _, err := (loginTransport{httpHost: selected}).RoundTrip(req); err == nil {
			t.Fatal("plain HTTP request succeeded")
		}
	}
}

func TestVerifyRejectsChallengeRedirectToAnotherRegistry(t *testing.T) {
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v2/", http.StatusTemporaryRedirect)
	}))
	defer registry.Close()
	err := Verify(t.Context(), registry.Listener.Addr().String(), "alice", "test-secret")
	if !errors.Is(err, errChallengeHost) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("registry redirected challenge = %v, want an unavailable registry with challenge host error", err)
	}
}

func TestVerifyInvalidHostAndDeadline(t *testing.T) {
	err := Verify(t.Context(), "https://invalid.example", "alice", "secret")
	const invalid = "registry host is invalid\n  hint: provide an explicit registry host"
	if err == nil || err.Error() != invalid || !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("invalid host error = %v, want %q", err, invalid)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	err = Verify(ctx, "registry.example.com", "alice", "secret")
	const timeout = "registry login timed out\n  registry: registry.example.com\n  hint: check the registry address, connectivity, and TLS configuration"
	if err == nil || err.Error() != timeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired deadline error = %v, want %q and deadline cause", err, timeout)
	}
}
