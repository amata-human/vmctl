// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCredentialStoreRoundTripAndDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "registry-auth.json")
	store := CredentialStore{Path: path}
	want := Credential{Username: "alice", Secret: "sensitive-token"}
	if err := store.Save(t.Context(), "registry.example.com", want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credential mode = %o", info.Mode().Perm())
	}
	got, ok, err := store.Load("registry.example.com")
	if err != nil || !ok || got != want {
		t.Fatalf("Load = %#v, %v, %v", got, ok, err)
	}
	removed, err := store.Delete(t.Context(), "registry.example.com")
	if err != nil || !removed {
		t.Fatalf("Delete = %v, %v", removed, err)
	}
	if _, ok, err := store.Load("registry.example.com"); err != nil || ok {
		t.Fatalf("credential remains after delete: %v, %v", ok, err)
	}
}

func TestCredentialStoreRejectsInsecureFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry-auth.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (CredentialStore{Path: path}).Load("registry.example.com"); err == nil {
		t.Fatal("insecure credential file was accepted")
	}
}

func TestCredentialServiceLoginAndLogout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "alice" || pass != "sensitive-token" {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	host := server.Listener.Addr().String()
	store := &recordingCredentialWriter{removed: true}
	service := CredentialService{newStore: func() (CredentialWriter, error) { return store, nil }}
	registry, err := service.Login(t.Context(), LoginRequest{
		Registry: host, Username: "alice", Secret: strings.NewReader("sensitive-token\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if registry != host || store.registry != registry ||
		store.credential != (Credential{Username: "alice", Secret: "sensitive-token"}) {
		t.Fatalf("login result/store = %q / %q %#v", registry, store.registry, store.credential)
	}
	if _, err := service.Login(t.Context(), LoginRequest{
		Registry: host, Username: "alice", Secret: strings.NewReader("bad-password"),
	}); err == nil {
		t.Fatal("rejected login succeeded")
	}
	if store.credential != (Credential{Username: "alice", Secret: "sensitive-token"}) {
		t.Fatal("failed login replaced the saved credentials")
	}
	loggedOut, err := service.Logout(t.Context(), registry)
	if err != nil {
		t.Fatal(err)
	}
	if loggedOut != registry || store.deleted != registry {
		t.Fatalf("logout result/store = %q / %q", loggedOut, store.deleted)
	}
}

func TestCredentialServiceReportsMultilineSecretExactly(t *testing.T) {
	service := CredentialService{newStore: func() (CredentialWriter, error) {
		t.Fatal("credential store opened for invalid secret")
		return nil, nil
	}}
	_, err := service.Login(t.Context(), LoginRequest{
		Registry: "registry.example.com", Username: "alice", Secret: strings.NewReader("first\nsecond\n"),
	})
	const want = "registry secret could not be read\n  registry: registry.example.com\n  hint: provide one non-empty token or password through standard input"
	if err == nil || err.Error() != want {
		t.Fatalf("Login() error = %q, want %q", err, want)
	}
}

func TestCredentialServiceReportsMissingLoginExactly(t *testing.T) {
	store := &recordingCredentialWriter{}
	service := CredentialService{newStore: func() (CredentialWriter, error) { return store, nil }}
	_, err := service.Logout(t.Context(), "registry.example.com")
	const want = "registry login was not found\n  registry: registry.example.com\n  hint: run 'vm image login' before accessing a private registry"
	if err == nil || err.Error() != want {
		t.Fatalf("Logout() error = %q, want %q", err, want)
	}
}

func TestCredentialServiceHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	service := NewCredentialService()
	_, err := service.Login(ctx, LoginRequest{
		Registry: "registry.example.com", Username: "alice", Secret: strings.NewReader("secret\n"),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Login() error = %v", err)
	}
}

type recordingCredentialWriter struct {
	registry   string
	credential Credential
	deleted    string
	removed    bool
}

func (s *recordingCredentialWriter) Save(_ context.Context, registry string, credential Credential) error {
	s.registry, s.credential = registry, credential
	return nil
}

func (s *recordingCredentialWriter) Delete(_ context.Context, registry string) (bool, error) {
	s.deleted = registry
	return s.removed, nil
}
