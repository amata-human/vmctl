// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestVolumeAndMachineAttachmentPersistAcrossStoreReopen(t *testing.T) {
	stateDir := t.TempDir()
	store := MustNew(stateDir)
	volume := domain.Volume{
		ID: "aa000000-0000-4000-8000-000000000031", Name: "demo/data",
		Path:      filepath.Join(store.Dir(), "volumes", "aa000000-0000-4000-8000-000000000031", "disk.raw"),
		SizeBytes: 8 << 30, Phase: domain.VolumeReady, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000031", Name: "node", State: domain.MachineStopped,
		Volumes: []domain.VolumeAttachment{{VolumeID: volume.ID, ReadOnly: true, Controller: "nvme"}},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	persisted, err := reopened.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.Volumes) != 1 || persisted.Volumes[0].VolumeID != volume.ID ||
		persisted.Volumes[0].Name != volume.Name || persisted.Volumes[0].Path != volume.Path || !persisted.Volumes[0].ReadOnly || persisted.Volumes[0].Controller != "nvme" {
		t.Fatalf("persisted attachments = %#v", persisted.Volumes)
	}
	listed, err := reopened.ResolveVolume(t.Context(), volume.Name)
	if err != nil {
		t.Fatal(err)
	}
	if listed.Path != volume.Path || listed.AttachedMachineID != machine.ID || listed.AttachedMachineName != machine.Name {
		t.Fatalf("listed volume = %#v", listed)
	}
	if _, err := reopened.Remove(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	replacement := domain.Machine{
		ID: "cc000000-0000-4000-8000-000000000031", Name: "replacement", State: domain.MachineStopped,
		Volumes: []domain.VolumeAttachment{{VolumeID: volume.ID}},
	}
	if err := reopened.Add(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	savedReplacement, err := reopened.Resolve(t.Context(), replacement.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(savedReplacement.Volumes) != 1 || savedReplacement.Volumes[0].Controller != "" {
		t.Fatalf("controller leaked from prior attachment: %+v", savedReplacement.Volumes)
	}
	reattached, err := reopened.ResolveVolume(t.Context(), volume.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reattached.AttachedMachineID != replacement.ID || reattached.Path != volume.Path {
		t.Fatalf("reattached volume = %#v", reattached)
	}
}

func TestVirtualMediaIsScopedToPowerBindingAndAttachedReadOnly(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", State: domain.MachineStopped}
	target := domain.Machine{ID: "target-id", Name: "host", State: domain.MachineStopped}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	mediaVolume := domain.Volume{
		ID: "media-id", Name: "media-media-id", Type: domain.VolumeTypeMedia,
		Path: filepath.Join(store.Dir(), "volumes", "media-id", "disk.raw"), SizeBytes: 4096,
		Phase: domain.VolumeReady, ContentSHA256: strings.Repeat("a", 64),
		OwnerBMCMachineID: bmc.ID, OwnerTargetID: target.ID, CreatedAt: time.Unix(2, 0).UTC(),
	}
	if err := store.AddVolume(t.Context(), mediaVolume); err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListMediaVolumes(t.Context(), bmc.ID, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Type != domain.VolumeTypeMedia || listed[0].OwnerBMCMachineName != bmc.Name || listed[0].OwnerTargetName != target.Name {
		t.Fatalf("listed media = %#v", listed)
	}
	inserted, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, mediaVolume.ID)
	if err != nil {
		t.Fatal(err)
	}
	if inserted.AttachedMachineID != target.ID {
		t.Fatalf("inserted media = %#v", inserted)
	}
	persistedTarget, err := store.Resolve(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(persistedTarget.Volumes) != 1 || persistedTarget.Volumes[0].Type != domain.VolumeTypeMedia ||
		!persistedTarget.Volumes[0].ReadOnly || persistedTarget.Volumes[0].OwnerBMCID != bmc.ID || persistedTarget.Volumes[0].OwnerTargetID != target.ID {
		t.Fatalf("target media attachments = %#v", persistedTarget.Volumes)
	}
	if _, err := store.BeginVolumeRemoval(t.Context(), mediaVolume.ID); !errors.Is(err, ErrManagedMediaVolume) {
		t.Fatalf("ordinary inserted media removal error = %v, want ErrManagedMediaVolume", err)
	}
	ejected, err := store.EjectMediaVolume(t.Context(), bmc.ID, target.ID, mediaVolume.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ejected.AttachedMachineID != "" {
		t.Fatalf("ejected media = %#v", ejected)
	}
	if _, err := store.BeginVolumeRemoval(t.Context(), mediaVolume.ID); !errors.Is(err, ErrManagedMediaVolume) {
		t.Fatalf("ordinary detached media removal error = %v, want ErrManagedMediaVolume", err)
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, "", time.Unix(3, 0)); err == nil {
		t.Fatal("power binding removal succeeded while owned media remained")
	}
	deleting, err := store.BeginMediaVolumeRemoval(t.Context(), bmc.ID, target.ID, mediaVolume.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deleting.Phase != domain.VolumeDeleting {
		t.Fatalf("deleting media phase = %q", deleting.Phase)
	}
	if err := store.RemoveDeletingVolume(t.Context(), mediaVolume.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, "", time.Unix(3, 0)); err != nil {
		t.Fatal(err)
	}
}

func TestVolumeCanBelongToOnlyOneMachine(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	volume := domain.Volume{
		ID: "aa000000-0000-4000-8000-000000000031", Name: "demo/data", Path: filepath.Join(store.Dir(), "volumes", "data.raw"),
		SizeBytes: 1 << 20, Phase: domain.VolumeReady, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	for index, name := range []string{"one", "two"} {
		err := store.Add(t.Context(), domain.Machine{
			ID: "machine-" + name, Name: name, State: domain.MachineStopped,
			Volumes: []domain.VolumeAttachment{{VolumeID: volume.ID}},
		})
		if index == 0 && err != nil {
			t.Fatal(err)
		}
		if index == 1 && !errors.Is(err, ErrVolumeInUse) {
			t.Fatalf("second Add error = %v, want ErrVolumeInUse", err)
		}
	}
}

// A BMC exposes an operating-system CD and a configuration CD, so a target
// holds two media at once; a third insertion is refused until one is ejected.
func TestInsertMediaVolumeHasNoDeviceCountQuota(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", State: domain.MachineStopped}
	target := domain.Machine{ID: "target-id", Name: "host", State: domain.MachineStopped}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"os", "config", "extra"} {
		if err := store.AddVolume(t.Context(), domain.Volume{
			ID: id, Name: "media-" + id, Type: domain.VolumeTypeMedia,
			Path: filepath.Join(store.Dir(), "volumes", id, "disk.raw"), SizeBytes: 4096,
			Phase: domain.VolumeReady, ContentSHA256: strings.Repeat("a", 64),
			OwnerBMCMachineID: bmc.ID, OwnerTargetID: target.ID, CreatedAt: time.Unix(2, 0).UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"os", "config"} {
		if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, id); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, "config"); err != nil {
		t.Fatalf("repeated insertion is not idempotent: %v", err)
	}
	if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, "extra"); err != nil {
		t.Fatal(err)
	}
	persisted, err := store.Resolve(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.Volumes) != 3 || persisted.Volumes[0].VolumeID != "os" || persisted.Volumes[1].VolumeID != "config" || persisted.Volumes[2].VolumeID != "extra" {
		t.Fatalf("target volumes = %+v, want os then config", persisted.Volumes)
	}
	if _, err := store.EjectMediaVolume(t.Context(), bmc.ID, target.ID, "os"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, "extra"); err != nil {
		t.Fatalf("insertion after eject: %v", err)
	}
}

// Each inserted medium holds its own slot, which selects its guest serial.
// Replacing one drive's medium reuses that drive's slot and leaves the other
// medium's slot unchanged.
func TestInsertMediaVolumeAssignsStableSlots(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", State: domain.MachineStopped}
	target := domain.Machine{ID: "target-id", Name: "host", State: domain.MachineStopped}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"os", "config", "replacement"} {
		if err := store.AddVolume(t.Context(), domain.Volume{
			ID: id, Name: "media-" + id, Type: domain.VolumeTypeMedia,
			Path: filepath.Join(store.Dir(), "volumes", id, "disk.raw"), SizeBytes: 4096,
			Phase: domain.VolumeReady, ContentSHA256: strings.Repeat("a", 64),
			OwnerBMCMachineID: bmc.ID, OwnerTargetID: target.ID, CreatedAt: time.Unix(2, 0).UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	slots := func() map[string]int {
		t.Helper()
		machine, err := store.Resolve(t.Context(), target.ID)
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]int{}
		for _, volume := range machine.Volumes {
			result[volume.VolumeID] = volume.MediaSlot
		}
		return result
	}
	for _, id := range []string{"os", "config", "config"} {
		if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, id); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	if got, want := slots(), map[string]int{"os": 0, "config": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("slots = %v, want %v", got, want)
	}
	if _, err := store.EjectMediaVolume(t.Context(), bmc.ID, target.ID, "os"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, target.ID, "replacement"); err != nil {
		t.Fatal(err)
	}
	if got, want := slots(), map[string]int{"config": 1, "replacement": 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("slots after replacing the first medium = %v, want %v", got, want)
	}
	if _, err := store.Update(t.Context(), target.ID, func(machine *domain.Machine) error {
		machine.CPUs = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := slots(), map[string]int{"config": 1, "replacement": 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("slots after a machine update = %v, want %v", got, want)
	}
}
