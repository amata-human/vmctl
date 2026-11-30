// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestNewPublicationSkipsZeroBlocks(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	path := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(path, make([]byte, 65537), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{ID: "zero-image", Tag: "test/zeros", DiskPath: path, Format: "raw", Arch: "x86_64", CreatedAt: time.Unix(1, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if image.IdentityVersion != 5 || !strings.HasPrefix(image.ContentDigest, "sha256-nz64k-v1:") {
		t.Fatalf("new publication still uses whole-file hashing: identity version %d, digest %s", image.IdentityVersion, image.ContentDigest)
	}
	const want = "sha256-nz64k-v1:4982f6ae69598f8164e0a9582ef5cb9ed7104871c83b2c8bb91d48723d59d9b3"
	if image.ContentDigest != want {
		t.Fatalf("zero-tail digest = %s; want %s", image.ContentDigest, want)
	}
	if err := store.VerifyImage(image); err != nil {
		t.Fatal(err)
	}
}
