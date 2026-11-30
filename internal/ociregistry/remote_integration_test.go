// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
)

func TestRemoteRegistryPull(t *testing.T) {
	rawReference := os.Getenv("VM_OCI_REGISTRY_REMOTE_REFERENCE")
	if rawReference == "" {
		t.Skip("set VM_OCI_REGISTRY_REMOTE_REFERENCE to run a native remote-registry pull")
	}
	reference, err := ParseReference(rawReference, false)
	if err != nil {
		t.Fatal(err)
	}
	store, err := DefaultCredentialStore()
	if err != nil {
		t.Fatal(err)
	}
	service := Service{Keychain: StoreKeychain{Store: store, Fallback: authn.DefaultKeychain}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	metadata, err := service.Pull(ctx, reference, filepath.Join(t.TempDir(), "image.vmi"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pulled manifest=%s vm=%s blobs=%d", metadata.ManifestDigest, metadata.VMHash, len(metadata.Blobs))
}
