// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/state"
)

type captureMachineFixture struct{ machine domain.Machine }

func (f captureMachineFixture) Destroy(context.Context, lifecycle.DestructionRequest) (domain.Machine, error) {
	return domain.Machine{}, errors.New("unexpected destroy")
}
func (f captureMachineFixture) WithCaptureMachine(_ context.Context, _ string, fn func(domain.Machine) (domain.Image, error)) (domain.Image, error) {
	return fn(f.machine)
}

type captureDiskFixture struct {
	bundleLayerInspector
	parent string
	rebase qemuimg.RebaseRequest
	fail   error
}

func (f *captureDiskFixture) CaptureDisk(_ context.Context, _ domain.Machine, parent, destination string) error {
	f.parent = parent
	if f.fail != nil {
		return f.fail
	}
	return os.WriteFile(destination, []byte("captured root disk"), 0600)
}
func (f *captureDiskFixture) Inspect(context.Context, string) (qemuimg.Info, error) {
	return qemuimg.Info{Format: "qcow2", FullBackingFilename: f.parent, VirtualSizeBytes: 2 << 30}, nil
}
func (f *captureDiskFixture) Rebase(_ context.Context, r qemuimg.RebaseRequest) error {
	f.rebase = r
	return nil
}

func TestCapturePinsOriginalParentAfterTagMoves(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "disk.qcow2")
	publish := func(id, content string) domain.Image {
		t.Helper()
		if err := os.WriteFile(source, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		image, err := store.PublishImage(t.Context(), domain.Image{ID: id, Tag: "base", DiskPath: source, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 1 << 30, CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return image
	}
	parent := publish("parent-v1", "original parent")
	replacement := publish("parent-v2", "replacement parent")
	disks := &captureDiskFixture{}
	service := NewImageService(store, captureMachineFixture{domain.Machine{Name: "node", Image: "base", BackingImageHash: parent.Hash, Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, SSHUser: "ubuntu"}}, nil)
	service.Capturer, service.Disks = disks, disks
	image, err := service.Capture(t.Context(), CaptureRequest{Target: "node", Tag: "captured"})
	if err != nil {
		t.Fatal(err)
	}
	if image.ParentHash != parent.Hash || image.ParentHash == replacement.Hash || disks.parent != parent.DiskPath {
		t.Fatalf("wrong parent: %#v", image)
	}
	if image.BuildInput != nil || image.SSHUser != "ubuntu" || !image.Managed {
		t.Fatalf("wrong metadata: %#v", image)
	}
	wantBacking := filepath.Join("..", strings.TrimPrefix(parent.Hash, "sha256:"), "disk.qcow2")
	if disks.rebase.BackingPath != wantBacking || !disks.rebase.Unsafe {
		t.Fatalf("rebase: %#v", disks.rebase)
	}
	chain, err := store.ResolveImageChain(t.Context(), image)
	if err != nil || len(chain) != 2 || chain[0].Hash != parent.Hash {
		t.Fatalf("chain: %#v, %v", chain, err)
	}
	staging, err := filepath.Glob(filepath.Join(store.Dir(), "image-capture-*"))
	if err != nil || len(staging) != 0 {
		t.Fatalf("staging: %v, %v", staging, err)
	}
	disks.fail = errors.New("backup failed")
	_, err = service.Capture(t.Context(), CaptureRequest{Target: "node", Tag: "failed"})
	if !errors.Is(err, disks.fail) {
		t.Fatalf("lost cause: %v", err)
	}
	if _, err := store.ResolveImage(t.Context(), "failed"); err == nil {
		t.Fatal("failed capture was published")
	}
}

func TestCaptureRejectsMachineWithoutParent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	disks := &captureDiskFixture{}
	service := NewImageService(store, captureMachineFixture{domain.Machine{Name: "node"}}, nil)
	service.Capturer, service.Disks = disks, disks
	_, err := service.Capture(t.Context(), CaptureRequest{Target: "node", Tag: "captured"})
	const want = "machine has no immutable backing image\n  machine: node"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
