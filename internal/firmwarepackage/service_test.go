// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package firmwarepackage

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

func packageFixture(t *testing.T) (*Service, name.Reference, func()) {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/simple:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	b, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	c := firmwareregistry.Client{}
	if _, err := c.Push(t.Context(), ref, []firmwareartifact.Bundle{b}, false); err != nil {
		t.Fatal(err)
	}
	return &Service{Store: store, Registry: c, Platform: b.Metadata.Platform}, ref, server.Close
}

func TestPullListsVerifiedPackageAndResolvesOfflineWithoutToolchain(t *testing.T) {
	s, ref, stop := packageFixture(t)
	t.Setenv("PATH", t.TempDir())
	entry, err := s.Pull(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	s.Registry = nil
	got, err := s.Resolve(t.Context(), ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != entry.Digest || got.FirmwarePath == "" {
		t.Fatalf("entry=%+v", got)
	}
	if _, err := os.Stat(got.FirmwarePath); err != nil {
		t.Fatal(err)
	}
	entries, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Digest != entry.Digest {
		t.Fatalf("entries=%+v", entries)
	}
	if _, err := s.Resolve(t.Context(), entry.Digest); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedInstallIsNeverListedAndIsRecovered(t *testing.T) {
	s, ref, _ := packageFixture(t)
	stage := filepath.Join(s.root(), ".install-crashed")
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "firmware.bin"), []byte("partial native firmware"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("partial package appeared ready")
	}
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("abandoned stage still exists: %v", err)
	}
	if _, err := s.Pull(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	entries, err = s.List(t.Context())
	if err != nil || len(entries) != 1 {
		t.Fatalf("retry=%+v,%v", entries, err)
	}
}

func TestPublishedPackageSurvivesInterruptedReferenceUpdate(t *testing.T) {
	s, ref, _ := packageFixture(t)
	entry, err := s.Pull(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.root(), "references.json")); err != nil {
		t.Fatal(err)
	}
	entries, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Digest != entry.Digest || entries[0].Reference != "" {
		t.Fatalf("ready package was lost: %+v", entries)
	}
	if _, err := s.Resolve(t.Context(), entry.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pull(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(t.Context(), ref.Name()); err != nil {
		t.Fatal(err)
	}
}

func TestCacheRejectsTamperedFirmware(t *testing.T) {
	s, ref, _ := packageFixture(t)
	entry, err := s.Pull(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry.FirmwarePath, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(t.Context(), ref.Name()); err == nil || err.Error() != "firmware package payload does not match its declared digest and size" {
		t.Fatalf("error=%v", err)
	}
}

func TestConcurrentPullsShareOneImmutablePackage(t *testing.T) {
	s, ref, _ := packageFixture(t)
	other, err := state.New(s.Store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	}()
	second := *s
	second.Store = other
	var wg sync.WaitGroup
	results := make(chan error, 4)
	for _, service := range []*Service{s, &second, s, &second} {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := service.Pull(t.Context(), ref); results <- err }()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	entries, err := s.List(t.Context())
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%+v,%v", entries, err)
	}
}

type cancelRegistry struct {
	Registry
	cancel context.CancelFunc
}

func (c cancelRegistry) Pull(ctx context.Context, ref name.Reference, p firmwareartifact.Platform) (firmwareartifact.Bundle, error) {
	b, err := c.Registry.Pull(ctx, ref, p)
	c.cancel()
	return b, err
}

func TestCanceledPullDoesNotPublishReadyPackage(t *testing.T) {
	s, ref, _ := packageFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.Registry = cancelRegistry{Registry: s.Registry, cancel: cancel}
	if _, err := s.Pull(ctx, ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	entries, err := s.List(t.Context())
	if err != nil || len(entries) != 0 {
		t.Fatalf("entries=%+v,%v", entries, err)
	}
}

func TestPushDirectoryAndCachedDigest(t *testing.T) {
	s, ref, _ := packageFixture(t)
	entry, err := s.Pull(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	target := ref.Context().Tag("copy")
	if digest, err := s.Push(t.Context(), entry.Digest, target, false); err != nil || digest != entry.Digest {
		t.Fatalf("republish=%s,%v", digest, err)
	}
	directory := t.TempDir()
	b, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "package.json"), b.Config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "firmware.bin"), b.Firmware, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Push(t.Context(), directory, ref.Context().Tag("from-directory"), false); err != nil {
		t.Fatal(err)
	}
}

func TestPinnedFirmwareRecoversByDigestAndRejectsTampering(t *testing.T) {
	s, ref, _ := packageFixture(t)
	original, err := s.Prepare(t.Context(), ref.Name(), "", "x86_64", "")
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	replacement.Metadata.Version = "2.0.0"
	if _, err := s.Registry.Push(t.Context(), ref, []firmwareartifact.Bundle{replacement}, true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(original.FirmwarePath)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Prepare(t.Context(), ref.Name(), original.Digest, "x86_64", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != original.Digest || got.Metadata.Version != "1.0.0" {
		t.Fatalf("pin drifted: %+v", got)
	}
	if _, err := s.Prepare(t.Context(), ref.Name(), original.Digest, "aarch64", ""); err == nil {
		t.Fatal("wrong guest accepted")
	}
	if err := os.WriteFile(got.FirmwarePath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prepare(t.Context(), ref.Name(), original.Digest, "x86_64", ""); err == nil {
		t.Fatal("corrupt cache accepted")
	}
}

func TestReferenceCacheSeparatesGuestArchitectures(t *testing.T) {
	s, ref, _ := packageFixture(t)
	amd, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	arm, err := firmwaretest.Bundle("arm64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Registry.Push(t.Context(), ref, []firmwareartifact.Bundle{amd, arm}, true); err != nil {
		t.Fatal(err)
	}
	first, err := s.Prepare(t.Context(), ref.Name(), "", "x86_64", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Prepare(t.Context(), ref.Name(), "", "aarch64", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Digest == second.Digest {
		t.Fatal("guest variants share a digest")
	}
	s.Registry = nil
	for _, arch := range []string{"x86_64", "aarch64"} {
		if _, err := s.Prepare(t.Context(), ref.Name(), "", arch, ""); err != nil {
			t.Fatal(err)
		}
	}
}
