// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package aptrepository

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type responseClient struct {
	status int
	body   string
	err    error
}

func (c responseClient) Do(*http.Request) (*http.Response, error) {
	if c.err != nil {
		return nil, c.err
	}
	return &http.Response{StatusCode: c.status, Body: io.NopCloser(strings.NewReader(c.body))}, nil
}

const testArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\ntest\n-----END PGP PUBLIC KEY BLOCK-----\n"

func TestNewLiveUsesVerifiedTLS12ForRepositoryBootstrap(t *testing.T) {
	client := NewLive(t.TempDir())
	httpClient, ok := client.http.(*http.Client)
	if !ok {
		t.Fatalf("HTTP client = %T", client.http)
	}
	transport, ok := httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("HTTP transport = %T", httpClient.Transport)
	}
	config := transport.TLSClientConfig
	if config == nil || config.MinVersion != tls.VersionTLS12 || config.MaxVersion != tls.VersionTLS12 || config.InsecureSkipVerify {
		t.Fatalf("TLS config = %#v", config)
	}
}

func TestConfigureDownloadsKeyAndAtomicallyInstallsScopedSource(t *testing.T) {
	root := t.TempDir()
	client := NewLive(root)
	client.http = responseClient{status: http.StatusOK, body: testArmoredKey}
	repository := testRepository()
	repository.ObsoleteSourcePaths = []string{"/etc/apt/sources.list.d/hashicorp.list"}
	legacyPath := filepath.Join(root, "etc/apt/sources.list.d/hashicorp.list")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte("legacy source\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := client.Configure(t.Context(), repository); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(root, strings.TrimPrefix(repository.KeyPath, "/"))
	key, err := os.ReadFile(keyPath)
	if err != nil || string(key) != testArmoredKey {
		t.Fatalf("installed key = %q, %v", key, err)
	}
	if info, err := os.Stat(keyPath); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("key mode = %v, %v", info, err)
	}
	sourcePath := filepath.Join(root, strings.TrimPrefix(repository.SourcePath, "/"))
	source, err := os.ReadFile(sourcePath)
	if err != nil || !strings.Contains(string(source), "Signed-By: "+repository.KeyPath) {
		t.Fatalf("installed source = %q, %v", source, err)
	}
	if _, err := os.Stat(legacyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy source remains: %v", err)
	}
}

func TestConfigureRejectsInvalidSigningKeyWithoutInstallingFiles(t *testing.T) {
	root := t.TempDir()
	client := NewLive(root)
	client.http = responseClient{status: http.StatusOK, body: "not a key"}
	repository := testRepository()

	err := client.Configure(t.Context(), repository)

	if !errors.Is(err, ErrInvalidSigningKey) {
		t.Fatalf("error = %v", err)
	}
	for _, path := range []string{repository.KeyPath, repository.SourcePath} {
		if _, statErr := os.Stat(filepath.Join(root, strings.TrimPrefix(path, "/"))); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("unexpected installed path %s: %v", path, statErr)
		}
	}
}

func TestConfigureClassifiesCanceledDownload(t *testing.T) {
	client := NewLive(t.TempDir())
	client.http = responseClient{err: context.Canceled}

	err := client.Configure(t.Context(), testRepository())

	if !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}
