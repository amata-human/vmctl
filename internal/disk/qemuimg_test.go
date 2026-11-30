// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package disk

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	qemuimgdry "github.com/NVIDIA/vmctl/internal/clients/qemuimg/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestCloneCreatesQCOW2Overlay(t *testing.T) {
	client := qemuimgdry.New()
	cloner := NewCloner(client)
	destination, err := cloner.Clone(t.Context(), domain.Image{Tag: "base", Format: "raw", DiskPath: "/images/base.raw"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	want := qemuimg.OverlayRequest{BackingPath: "/images/base.raw", BackingFormat: "raw", Destination: destination, Format: "qcow2"}
	if len(actions) != 1 || actions[0].Overlay == nil || *actions[0].Overlay != want {
		t.Fatalf("actions = %#v, want overlay %#v", actions, want)
	}
}

func TestCloneMapsMissingToolDiagnostic(t *testing.T) {
	client := qemuimgdry.New()
	client.AddFault(qemuimgdry.Fault{Operation: qemuimg.OperationCreateOverlay, Err: qemuimg.ErrNotInstalled})
	_, err := NewCloner(client).Clone(t.Context(), domain.Image{Tag: "base", Format: "qcow2", DiskPath: "/images/base.qcow2"}, t.TempDir())
	const want = "machine disk tool is not installed\n  image: base\n  required executable: qemu-img\n  hint: install qemu-img and retry"
	if err == nil || err.Error() != want || !errors.Is(err, qemuimg.ErrNotInstalled) {
		t.Fatalf("clone error = %v, want %q", err, want)
	}
}

func TestObserveReportsMachineOverlayAllocationAndCapacity(t *testing.T) {
	client := &sharedInspectionClient{Client: qemuimgdry.New()}
	client.SetInfo("/machines/node/disk.qcow2", qemuimg.Info{ActualSizeBytes: 3 << 30, VirtualSizeBytes: 220 << 30})
	observation, err := NewCloner(client).Observe(t.Context(), domain.Machine{Name: "node", DiskPath: "/machines/node/disk.qcow2"})
	if err != nil {
		t.Fatal(err)
	}
	want := domain.MachineDisk{AllocatedSizeBytes: 3 << 30, VirtualSizeBytes: 220 << 30}
	if observation != want {
		t.Fatalf("observation = %#v, want %#v", observation, want)
	}
	if !client.shared {
		t.Fatal("machine disk observation did not request shared inspection")
	}
}

func TestObserveMapsInspectionFailureDiagnostic(t *testing.T) {
	client := qemuimgdry.New()
	_, err := NewCloner(client).Observe(t.Context(), domain.Machine{Name: "node", DiskPath: "/machines/node/disk.qcow2"})
	const want = "machine disk could not be inspected\n  machine: node\n  expected path: /machines/node/disk.qcow2\n  disk tool: qemu-img\n  system error: no dry-run qemu-img info for /machines/node/disk.qcow2"
	if err == nil || err.Error() != want {
		t.Fatalf("Observe() error = %v, want %q", err, want)
	}
}

func TestCopyCreatesIndependentQCOW2(t *testing.T) {
	client := qemuimgdry.New()
	cloner := NewCloner(client)
	destination, err := cloner.Copy(t.Context(), "/machines/source.qcow2", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	want := qemuimg.ConvertRequest{Source: "/machines/source.qcow2", Destination: destination, Format: "qcow2"}
	if len(actions) != 1 || actions[0].Convert == nil || *actions[0].Convert != want {
		t.Fatalf("actions = %#v, want conversion %#v", actions, want)
	}
}

type sharedInspectionClient struct {
	*qemuimgdry.Client
	shared bool
}

func (c *sharedInspectionClient) InspectShared(ctx context.Context, path string) (qemuimg.Info, error) {
	c.shared = true
	return c.Inspect(ctx, path)
}
