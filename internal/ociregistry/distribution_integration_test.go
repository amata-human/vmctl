// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestServiceV3DistributionRegistry(t *testing.T) {
	address := strings.TrimSpace(os.Getenv("VM_OCI_REGISTRY_ADDRESS"))
	if address == "" {
		t.Skip("set VM_OCI_REGISTRY_ADDRESS through the oci-registry L0 acceptance test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if !strings.HasPrefix(address, "127.0.0.1:") {
		t.Fatalf("registry address = %q, want a loopback address", address)
	}
	waitForDistributionRegistry(t, ctx, "http://"+address)

	chunkSize := int64(64 << 10)
	path, source := writePayloadVMI(t, bytes.Repeat([]byte{0xab}, int(chunkSize+1)))
	prepared, cleanup, err := imageFromVMIWithPolicy(path, source.Hash, source.Arch, chunkPolicy{
		payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	reference, err := ParseReference(address+"/vm-test/chunked:v3", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(reference, prepared, remote.WithJobs(parallelLayerJobs)); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "distribution.vmi")
	metadata, err := (Service{}).Pull(ctx, reference, destination)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.VMHash != source.Hash || len(metadata.Blobs) != 2 {
		t.Fatalf("Distribution round-trip metadata = %#v", metadata)
	}
}

func waitForDistributionRegistry(t *testing.T, ctx context.Context, registryURL string) {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, registryURL+"/v2/", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			closeErr := response.Body.Close()
			if response.StatusCode == http.StatusOK && closeErr == nil {
				return
			}
			if closeErr != nil {
				t.Fatal(closeErr)
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
