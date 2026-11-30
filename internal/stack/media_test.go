// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackVolumeComparisonExcludesOnlyManagedMedia(t *testing.T) {
	data := domain.VolumeAttachment{VolumeID: "data", Type: domain.VolumeTypeData}
	other := domain.VolumeAttachment{VolumeID: "other", Type: domain.VolumeTypeData, ReadOnly: true}
	media := domain.VolumeAttachment{VolumeID: "media", Type: domain.VolumeTypeMedia, ReadOnly: true, OwnerBMCID: "bmc", OwnerTargetID: "node"}
	for _, test := range []struct {
		name     string
		declared []domain.VolumeAttachment
		attached []domain.VolumeAttachment
		want     bool
	}{
		{name: "empty", want: true},
		{name: "media only", attached: []domain.VolumeAttachment{media}, want: true},
		{name: "data and media", declared: []domain.VolumeAttachment{data}, attached: []domain.VolumeAttachment{data, media}, want: true},
		{name: "media before data", declared: []domain.VolumeAttachment{data}, attached: []domain.VolumeAttachment{media, data}, want: true},
		{name: "media between data", declared: []domain.VolumeAttachment{data, other}, attached: []domain.VolumeAttachment{data, media, other}, want: true},
		{name: "legacy untyped data", declared: []domain.VolumeAttachment{{VolumeID: "data"}}, attached: []domain.VolumeAttachment{data, media}, want: true},
		{name: "undeclared data", attached: []domain.VolumeAttachment{data, media}},
		{name: "missing data", declared: []domain.VolumeAttachment{data}, attached: []domain.VolumeAttachment{media}},
		{name: "changed data", declared: []domain.VolumeAttachment{other}, attached: []domain.VolumeAttachment{data, media}},
		{name: "explicit default controller", declared: []domain.VolumeAttachment{{VolumeID: "data", Controller: "virtio-blk-pci"}}, attached: []domain.VolumeAttachment{data, media}, want: true},
		{name: "changed controller", declared: []domain.VolumeAttachment{{VolumeID: "data", Controller: "nvme"}}, attached: []domain.VolumeAttachment{data, media}},
		{name: "changed access", declared: []domain.VolumeAttachment{{VolumeID: "data", ReadOnly: true}}, attached: []domain.VolumeAttachment{data, media}},
		{name: "reordered data", declared: []domain.VolumeAttachment{other, data}, attached: []domain.VolumeAttachment{data, media, other}},
		{name: "untyped attachment is not media", attached: []domain.VolumeAttachment{{VolumeID: "media"}}},
		{name: "media cannot satisfy declared data", declared: []domain.VolumeAttachment{{VolumeID: "media", ReadOnly: true}}, attached: []domain.VolumeAttachment{media}},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := append([]domain.VolumeAttachment(nil), test.attached...)
			if got := sameVolumeAttachments(test.declared, test.attached); got != test.want {
				t.Fatalf("volume comparison = %t, want %t", got, test.want)
			}
			if !reflect.DeepEqual(test.attached, before) {
				t.Fatal("comparison modified existing volume attachments")
			}
		})
	}
}

func TestStackUpPreservesManagedMedia(t *testing.T) {
	for _, test := range []struct {
		name             string
		appendNIC        bool
		declared         bool
		changeData       bool
		changeController bool
	}{
		{name: "unchanged media-only stack"},
		{name: "NIC append with media", appendNIC: true},
		{name: "NIC append with data and media", appendNIC: true, declared: true},
		{name: "data access change preserves media", declared: true, changeData: true},
		{name: "data controller change preserves media", declared: true, changeController: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			admin := domain.MachineNIC{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"}
			fabric := domain.MachineNIC{AttachmentID: "fabric-id", NetworkID: "fabric-id", NetworkName: "fabric", MAC: "02:00:00:00:00:02"}
			for _, network := range []domain.Network{{ID: "admin-id", Name: "admin", Bridge: "vmbadmin"}, {ID: "fabric-id", Name: "fabric", Bridge: "vmbfabric"}} {
				if err := store.AddNetwork(t.Context(), network); err != nil {
					t.Fatal(err)
				}
			}
			machine := matchingStackMachine(domain.MachineRunning, []domain.MachineNIC{admin})
			machine.Arch = "aarch64" // Appending an ARM NIC must retain the restart gate.
			machine.DiskPath = "/retained/disk.qcow2"
			machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot", NetworkTopologyVersion: 1}
			var declared []domain.VolumeAttachment
			if test.declared {
				volume := domain.Volume{ID: "data-id", Name: "demo/data", Type: domain.VolumeTypeData, Path: filepath.Join(store.Dir(), "volumes", "data-id", "disk.raw"), SizeBytes: 4096, Phase: domain.VolumeReady, Stack: "demo"}
				if err := store.AddVolume(t.Context(), volume); err != nil {
					t.Fatal(err)
				}
				declared = []domain.VolumeAttachment{{VolumeID: volume.ID}}
				machine.Volumes = append([]domain.VolumeAttachment(nil), declared...)
			}
			bmc := domain.Machine{ID: "bmc-id", Name: "bmc", State: domain.MachineStopped}
			for _, current := range []domain.Machine{machine, bmc} {
				if err := store.Add(t.Context(), current); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, machine.ID, time.Unix(1, 0)); err != nil {
				t.Fatal(err)
			}
			media := domain.Volume{ID: "media-id", Name: "media-media-id", Type: domain.VolumeTypeMedia,
				Path: filepath.Join(store.Dir(), "volumes", "media-id", "disk.raw"), SizeBytes: 4096,
				Phase: domain.VolumeReady, ContentSHA256: strings.Repeat("a", 64),
				OwnerBMCMachineID: bmc.ID, OwnerTargetID: machine.ID, CreatedAt: time.Unix(2, 0)}
			if err := store.AddVolume(t.Context(), media); err != nil {
				t.Fatal(err)
			}
			if _, err := store.InsertMediaVolume(t.Context(), bmc.ID, machine.ID, media.ID); err != nil {
				t.Fatal(err)
			}
			before, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			runtime := &recordingRuntime{store: store}
			service := NewStackService(store, runtime)
			nics := []NICConfig{{Network: "admin"}}
			desiredNICs := []domain.MachineNIC{admin}
			if test.appendNIC {
				nics = append(nics, NICConfig{Network: "fabric"})
				desiredNICs = append(desiredNICs, fabric)
			}
			config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {NICs: nics}}}
			targets, err := service.ResolveUp(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			resolved := matchingResolvedStackMachine(before, desiredNICs)
			resolved.Volumes = declared
			if test.changeData {
				resolved.Volumes[0].ReadOnly = true
			}
			request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
			if test.changeController {
				resolved.Volumes[0].Controller = "nvme"
			}
			if test.appendNIC || test.changeData || test.changeController {
				_, err := service.Up(t.Context(), config, targets, request)
				var restart *GuestRestartRequiredError
				if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
					t.Fatalf("missing restart authorization error = %v", err)
				}
				if len(runtime.events) != 0 {
					t.Fatalf("restart authorization caused effects: %v", runtime.events)
				}
				request.RestartAuthorized, request.ForceRestart = true, true
			}
			_, err = service.Up(t.Context(), config, targets, request)
			if err != nil {
				t.Fatal(err)
			}
			wantEvents := []string{"inspect-exports:demo"}
			if test.appendNIC {
				wantEvents = []string{"kill:machine-id", "update-networks:machine-id:admin,fabric", "start:machine-id", "inspect-exports:demo"}
			}
			if test.changeData || test.changeController {
				wantEvents = []string{"kill:machine-id", "update-hardware:machine-id", "start:machine-id", "inspect-exports:demo"}
			}
			if !reflect.DeepEqual(runtime.events, wantEvents) {
				t.Fatalf("events=%v, want %v", runtime.events, wantEvents)
			}

			after, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			expectedVolumes := append([]domain.VolumeAttachment(nil), before.Volumes...)
			if test.changeData {
				for i := range expectedVolumes {
					if expectedVolumes[i].Type != domain.VolumeTypeMedia {
						expectedVolumes[i].ReadOnly = true
					}
				}
			}
			if test.changeController {
				for i := range expectedVolumes {
					if expectedVolumes[i].Type != domain.VolumeTypeMedia {
						expectedVolumes[i].Controller = "nvme"
					}
				}
			}
			if after.ID != before.ID || after.DiskPath != before.DiskPath || !reflect.DeepEqual(after.Volumes, expectedVolumes) {
				t.Fatalf("stack changed retained identity, disk or attachments: before=%#v after=%#v", before, after)
			}
			persisted, err := store.ResolveVolume(t.Context(), media.ID)
			if err != nil {
				t.Fatal(err)
			}
			if persisted.AttachedMachineID != machine.ID || persisted.OwnerBMCMachineID != bmc.ID || persisted.OwnerTargetID != machine.ID || persisted.ContentSHA256 != media.ContentSHA256 {
				t.Fatalf("managed media ownership/content changed: %#v", persisted)
			}
		})
	}
}
