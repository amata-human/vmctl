// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/state"
)

type captureFixture struct {
	machine domain.Machine
	parent  string
}

func (f *captureFixture) Destroy(context.Context, lifecycle.DestructionRequest) (domain.Machine, error) {
	return domain.Machine{}, errors.New("unexpected destroy")
}
func (f *captureFixture) WithCaptureMachine(_ context.Context, _ string, fn func(domain.Machine) (domain.Image, error)) (domain.Image, error) {
	return fn(f.machine)
}
func (f *captureFixture) CaptureDisk(_ context.Context, _ domain.Machine, parent, destination string) error {
	f.parent = parent
	return os.WriteFile(destination, []byte("captured sectors"), 0600)
}
func (f *captureFixture) Inspect(context.Context, string) (qemuimg.Info, error) {
	return qemuimg.Info{Format: "qcow2", FullBackingFilename: f.parent, VirtualSizeBytes: 1 << 30}, nil
}
func (*captureFixture) Rebase(context.Context, qemuimg.RebaseRequest) error { return nil }
func (*captureFixture) CreateOverlay(context.Context, qemuimg.OverlayRequest) error {
	return errors.New("unexpected overlay")
}
func (*captureFixture) Convert(context.Context, qemuimg.ConvertRequest) error {
	return errors.New("unexpected convert")
}

func TestCapturedLayerRegistryRoundTripPreservesParent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	disk := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(disk, []byte("base sectors"), 0600); err != nil {
		t.Fatal(err)
	}
	parent, err := store.PublishImage(t.Context(), domain.Image{ID: "parent", Tag: "base", DiskPath: disk, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 1 << 30, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &captureFixture{machine: domain.Machine{Name: "node", Arch: "x86_64", BackingImageHash: parent.Hash}}
	images := vmimage.NewImageService(store, fixture, nil)
	images.Capturer, images.Disks = fixture, fixture
	captured, err := images.Capture(t.Context(), vmimage.CaptureRequest{Target: "node", Tag: "captured"})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := store.ResolveImageChain(t.Context(), captured)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := ParseReference(newTestRegistry(t)+"/capture/saved:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	transport := Service{}
	pushed, err := transport.PushBundle(t.Context(), reference, imageartifact.Bundle{Image: captured, Layers: chain, Source: imageartifact.Source{Name: captured.Tag, Version: captured.Version, CreatedAt: captured.CreatedAt}}, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	pulled, metadata, err := transport.PullBundle(t.Context(), reference, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if metadata.VMHash != captured.Hash || pushed.VMHash != captured.Hash || len(pulled.Layers) != 2 || pulled.Layers[0].Hash != parent.Hash || pulled.Image.ParentHash != parent.Hash || pulled.Image.Hash != captured.Hash {
		t.Fatalf("registry changed captured chain: %#v %#v", metadata, pulled)
	}
}
