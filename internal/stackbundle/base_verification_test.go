// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestPreflightSharedBaseVerification(t *testing.T) {
	s, _, _ := fixture(t)
	base, err := s.Store.ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(disk, []byte("child layer"), 0600); err != nil {
		t.Fatal(err)
	}
	child, err := s.Store.PublishImage(t.Context(), domain.Image{
		ID: "child", Tag: "child", DiskPath: disk, Format: "qcow2", Arch: base.Arch,
		ParentHash: base.Hash, VirtualSizeBytes: base.VirtualSizeBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	verify := uniqueImageVerifier(func(ctx context.Context, image domain.Image) error {
		counts[image.Hash]++
		return s.Store.VerifyImageContext(ctx, image)
	})
	for _, image := range []domain.Image{base, child, child, base} {
		if _, err := s.resolveBaseWithVerifier(t.Context(), image.Hash, image.Arch, verify); err != nil {
			t.Fatal(err)
		}
	}
	if counts[base.Hash] != 1 || counts[child.Hash] != 1 {
		t.Fatalf("verification counts: %v", counts)
	}
	if _, err := s.resolveBaseWithVerifier(t.Context(), base.Hash, "wrong-architecture", verify); err == nil {
		t.Fatal("cached verification bypassed compatibility check")
	}
	if err := os.WriteFile(base.DiskPath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	nextPreflight := uniqueImageVerifier(s.Store.VerifyImageContext)
	if _, err := s.resolveBaseWithVerifier(t.Context(), child.Hash, child.Arch, nextPreflight); err == nil {
		t.Fatal("new preflight accepted corrupt shared ancestor")
	}
}

func TestUniqueImageVerifierFailuresAndIdentity(t *testing.T) {
	want := errors.New("verification failed")
	calls := 0
	verify := uniqueImageVerifier(func(context.Context, domain.Image) error {
		calls++
		if calls == 1 {
			return want
		}
		return nil
	})
	image := domain.Image{Hash: "hash", DiskPath: "path", ContentDigest: "digest", SizeBytes: 1, Managed: true}
	if err := verify(t.Context(), image); !errors.Is(err, want) {
		t.Fatalf("got %v", err)
	}
	if err := verify(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	if err := verify(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("failed check cached or successful check repeated: %d", calls)
	}
	for _, mutate := range []func(*domain.Image){
		func(i *domain.Image) { i.DiskPath = "other" },
		func(i *domain.Image) { i.ContentDigest = "other" },
		func(i *domain.Image) { i.SizeBytes++ },
		func(i *domain.Image) { i.Managed = false },
	} {
		other := image
		mutate(&other)
		before := calls
		if err := verify(t.Context(), other); err != nil {
			t.Fatal(err)
		}
		if calls != before+1 {
			t.Fatal("different integrity expectations reused verification")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := verify(ctx, image); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestFreezeRejectsCorruptBaseBeforePausing(t *testing.T) {
	s, path, runtime := fixture(t)
	base, err := s.Store.ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base.DiskPath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err == nil {
		t.Fatal("accepted corrupt base")
	}
	if runtime.paused {
		t.Fatal("paused before checking base integrity")
	}
}
