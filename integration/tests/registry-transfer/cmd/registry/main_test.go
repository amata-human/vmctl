// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/ociregistry"
	registryserver "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestAuthenticatedRegistry(t *testing.T) {
	server := httptest.NewServer(authenticatedRegistry(registryserver.New(), "builder", "test-password"))
	t.Cleanup(server.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/v2/", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := response.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want %d", response.StatusCode, http.StatusUnauthorized)
	}
	if response.Header.Get("WWW-Authenticate") == "" {
		t.Fatal("anonymous response omitted an authentication challenge")
	}

	request, err = http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/v2/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("builder", "test-password")
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := response.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authenticated status = %d, want %d", response.StatusCode, http.StatusOK)
	}
}

func TestStreamingUploadHandlerStoresUploadWithoutRetainingStagingFile(t *testing.T) {
	storage := t.TempDir()
	blobs, err := newStreamingDiskBlobStore(storage)
	if err != nil {
		t.Fatal(err)
	}
	handler := newStreamingUploadHandler(
		registryserver.New(registryserver.WithBlobHandler(blobs)), blobs,
	)
	t.Cleanup(func() {
		if err := handler.Close(); err != nil {
			t.Errorf("close streaming registry: %v", err)
		}
	})
	server := httptest.NewServer(authenticatedRegistry(handler, "builder", "test-password"))
	t.Cleanup(server.Close)

	response := registryRequest(t, http.MethodPost, server.URL+"/v2/vm/large/blobs/uploads/", nil)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("initiate upload status = %d, want %d", response.StatusCode, http.StatusAccepted)
	}
	location := response.Header.Get("Location")
	closeRegistryResponse(t, response)
	if location == "" {
		t.Fatal("upload initiation omitted Location")
	}
	resolved, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	resolved.Path = location

	payload := bytes.Repeat([]byte("registry-streaming-payload"), 100_000)
	response = registryRequest(t, http.MethodPatch, resolved.String(), bytes.NewReader(payload))
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("stream upload status = %d, want %d", response.StatusCode, http.StatusAccepted)
	}
	closeRegistryResponse(t, response)
	stagedEntries, err := os.ReadDir(filepath.Join(storage, ".uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if len(stagedEntries) != 1 {
		t.Fatalf("stream upload created %d staging files, want 1", len(stagedEntries))
	}
	stagedInfo, err := stagedEntries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	resolved.RawQuery = "digest=sha256:" + hex.EncodeToString(digest[:])
	response = registryRequest(t, http.MethodPut, resolved.String(), nil)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("commit upload status = %d, want %d", response.StatusCode, http.StatusCreated)
	}
	closeRegistryResponse(t, response)

	response = registryRequest(t, http.MethodGet, server.URL+"/v2/vm/large/blobs/sha256:"+hex.EncodeToString(digest[:]), nil)
	got, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal(errors.Join(readErr, closeErr))
	}
	if response.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("stored upload status/content = %d / %d bytes", response.StatusCode, len(got))
	}
	publishedInfo, err := os.Stat(filepath.Join(storage, "sha256", hex.EncodeToString(digest[:])))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(stagedInfo, publishedInfo) {
		t.Fatal("committing the upload copied its data instead of renaming the staging file")
	}
	entries, err := os.ReadDir(filepath.Join(storage, ".uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("committed upload retained %d staging files", len(entries))
	}
}

func TestInspectRegistryReportsProductionChunkPlan(t *testing.T) {
	chain := `{"schema":"vm.image/registry/v3","topHash":"sha256:test","chunkSizeBytes":4294967296,"layers":[{"metadata":{"disk":{"sizeBytes":4294967297}},"blobCount":2}]}`
	config := v1.ConfigFile{}
	config.Config.Labels = map[string]string{
		ociregistry.LabelArtifactSchema:   ociregistry.ArtifactSchema,
		ociregistry.LabelArtifactManifest: chain,
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	configHash := sha256.Sum256(configJSON)
	configDigest := "sha256:" + hex.EncodeToString(configHash[:])
	manifest := v1.Manifest{
		Config: v1.Descriptor{Digest: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(configHash[:])}},
		Layers: []v1.Descriptor{
			{Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}},
			{Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("b", 64)}},
		},
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		username, password, ok := request.BasicAuth()
		if !ok || username != "builder" || password != "test-password" {
			http.Error(response, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch request.URL.Path {
		case "/v2/vm/large/manifests/acceptance":
			response.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			if _, err := response.Write(manifestJSON); err != nil {
				t.Errorf("write manifest response: %v", err)
			}
		case "/v2/vm/large/blobs/" + configDigest:
			if _, err := response.Write(configJSON); err != nil {
				t.Errorf("write config response: %v", err)
			}
		default:
			http.NotFound(response, request)
		}
	}))
	t.Cleanup(server.Close)

	var output bytes.Buffer
	err = run([]string{
		"inspect", "--registry", server.URL, "--repository", "vm/large",
		"--reference", "acceptance", "--username", "builder", "--password-stdin",
	}, strings.NewReader("test-password\n"), &output)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"schema":"vm.image/registry/v3","chunkSizeBytes":4294967296,"logicalLayerCount":1,"physicalBlobCount":2,"layers":[{"sizeBytes":4294967297,"blobCount":2}]}` + "\n"
	if output.String() != want {
		t.Fatalf("inspection output = %q, want %q", output.String(), want)
	}
}

func registryRequest(t *testing.T, method, endpoint string, body io.Reader) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, endpoint, body)
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("builder", "test-password")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func closeRegistryResponse(t *testing.T, response *http.Response) {
	t.Helper()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
}
