// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	vmbackend "github.com/NVIDIA/vmctl/internal/backend"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func mediaBootMachine() domain.Machine {
	selection := &domain.MediaBootSelection{MediaID: "installer", SHA256: strings.Repeat("a", 64), BMCID: "bmc"}
	return domain.Machine{ID: "target", Name: "node", DiskPath: "/root.qcow2", BootOnceNetwork: true,
		BootSetting: &domain.BootSetting{ID: "media", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: selection}}, Volumes: []domain.VolumeAttachment{{VolumeID: "installer", Path: "/media.raw", Type: domain.VolumeTypeMedia,
			ReadOnly: true, OwnerBMCID: "bmc", OwnerTargetID: "target", ContentSHA256: selection.SHA256}}}
}

func TestMediaBootAdapterPreservesPersistentPolicyAndExactID(t *testing.T) {
	machine := mediaBootMachine()
	request := startRequest(machine, domain.NetworkAttachment{AllowEgress: true}, vmbackend.StartOptions{})
	if request.BootOnceNetwork || request.BootOnceVolumeID != "installer" || request.Volumes[0].ID != "installer" || !request.Volumes[0].ReadOnly || !request.Volumes[0].Media ||
		request.Volumes[0].Serial != domain.MediaVolumeSerial("bmc", "target", 0) {
		t.Fatalf("request = %#v", request)
	}
	if !machine.BootOnceNetwork {
		t.Fatal("persistent policy changed")
	}
	machine.BootSetting = nil
	normal := startRequest(machine, domain.NetworkAttachment{AllowEgress: true}, vmbackend.StartOptions{})
	if normal.BootOnceNetwork || normal.BootOnceVolumeID != "" {
		t.Fatalf("normal policy = %#v", normal)
	}
	machine.BootSetting = testNetworkSetting(true)
	network := startRequest(machine, domain.NetworkAttachment{AllowEgress: true}, vmbackend.StartOptions{})
	if !network.BootOnceNetwork || network.BootOnceVolumeID != "" {
		t.Fatalf("explicit network request = %#v", network)
	}
}

func TestMediaBootAdapterRequiresGateAndKeepsFailureCause(t *testing.T) {
	machine := mediaBootMachine()
	client := qemudry.New(t.TempDir())
	backend := NewWithClient(client)
	if _, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{}); err == nil || err.Error() != "media boot requires a durable execution gate" {
		t.Fatalf("missing gate = %v", err)
	}
	failure := errors.New("commit failure")
	_, err := backend.StartWithBootGate(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{}, func(context.Context) error { return failure })
	if !errors.Is(err, failure) {
		t.Fatalf("gate cause lost: %v", err)
	}
	if len(client.Machines()) != 0 {
		t.Fatal("dry runtime executed after failed gate")
	}
	client.AddFault(qemudry.Fault{Operation: toolqemu.OperationStart, Occurrence: 2, Point: qemudry.AfterEffect, Err: failure})
	_, err = backend.StartWithBootGate(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{}, func(context.Context) error { return nil })
	if !errors.Is(err, failure) {
		t.Fatalf("uncertain launch was treated as success: %v", err)
	}
}

func TestDeviceBootAdapterUsesManagedOneTimeMedia(t *testing.T) {
	selection := &domain.MediaBootSelection{MediaID: "device-media", OwnerDevice: &domain.DeviceMediaOwner{DeviceID: "board", Port: "chip", BindingID: "binding", Epoch: "epoch"}, SizeBytes: 512, SHA256: strings.Repeat("a", 64)}
	machine := domain.Machine{ID: "target", DiskPath: "/root.qcow2", BootIntent: &domain.BootIntent{ID: "intent", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: selection}}}
	volume := domain.Volume{ID: selection.MediaID, Type: domain.VolumeTypeMedia, Path: "/state/volumes/device-media/disk.raw", OwnerTargetID: "target", OwnerDevice: selection.OwnerDevice, ContentSHA256: selection.SHA256, SizeBytes: selection.SizeBytes}
	attached := volume.BootAttachment()
	options := vmbackend.StartOptions{BootMedia: &attached}
	request := startRequest(machine, domain.NetworkAttachment{}, options)
	if request.BootOnceVolumeID != selection.MediaID || request.BootOnceNetwork || len(request.Volumes) != 1 || !request.Volumes[0].ReadOnly || request.Volumes[0].Path != options.BootMedia.Path {
		t.Fatalf("request=%+v", request)
	}
	client := qemudry.New(t.TempDir())
	backend := NewWithClient(client)
	if _, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{}, options); err == nil || err.Error() != "media boot requires a durable execution gate" {
		t.Fatalf("ungated boot=%v", err)
	}
	machine.BootIntent = nil
	normal := startRequest(machine, domain.NetworkAttachment{}, options)
	if normal.BootOnceVolumeID != "" || len(normal.Volumes) != 0 {
		t.Fatal("device media leaked into ordinary disk boot")
	}
}

func TestMediaBootAttachmentOrderingSurvivesRecovery(t *testing.T) {
	for _, ownerKind := range []string{"bmc", "device"} {
		t.Run(ownerKind, func(t *testing.T) {
			machine := mediaBootMachine()
			data := domain.VolumeAttachment{VolumeID: "data", Type: domain.VolumeTypeData, Path: "/data.raw"}
			attached := machine.Volumes[0]
			machine.Volumes = append([]domain.VolumeAttachment{data}, machine.Volumes...)
			selectedIndex := 1
			serial := domain.MediaVolumeSerial("bmc", "target", 0)
			if ownerKind == "device" {
				owner := &domain.DeviceMediaOwner{DeviceID: "board", Port: "chip", BindingID: "binding", Epoch: "epoch"}
				machine.BootSetting.Option.Media.BMCID = ""
				machine.BootSetting.Option.Media.OwnerDevice = owner
				machine.BootSetting.Option.Media.SizeBytes = 512
				attached.OwnerBMCID, attached.OwnerDevice, attached.SizeBytes = "", owner, 512
				machine.Volumes = machine.Volumes[:1]
				selectedIndex = 0
				serial = domain.VolumeSerial(attached.VolumeID)
			}
			original := append([]domain.VolumeAttachment(nil), machine.Volumes...)
			request := startRequest(machine, domain.NetworkAttachment{}, vmbackend.StartOptions{BootMedia: &attached})
			if len(request.Volumes) != 2 || request.Volumes[selectedIndex].ID != attached.VolumeID || request.Volumes[selectedIndex].Serial != serial || request.Volumes[1-selectedIndex].ID != "data" {
				t.Fatalf("boot changed runtime slots: %+v", request.Volumes)
			}
			if !reflect.DeepEqual(machine.Volumes, original) {
				t.Fatal("transient attachment changed persistent volumes")
			}
		})
	}
}

// Two media inserted through one BMC/target pair must not share a guest serial,
// or they contend for one /dev/disk/by-id/virtio-<serial> name. The selected
// boot medium keeps its slot's serial.
func TestBMCMediaSlotsHaveDistinctSerials(t *testing.T) {
	machine := mediaBootMachine()
	config := machine.Volumes[0]
	config.VolumeID, config.Path, config.MediaSlot = "config", "/config.raw", 1
	machine.Volumes = append(machine.Volumes, config)
	machine.BootSetting.Option.Media.MediaID = "config"
	boot := domain.Volume{ID: "config", Name: "config", Type: domain.VolumeTypeMedia, Path: "/config.raw",
		OwnerBMCMachineID: "bmc", OwnerTargetID: "target", ContentSHA256: machine.BootSetting.Option.Media.SHA256}.BootAttachment()
	request := startRequest(machine, domain.NetworkAttachment{AllowEgress: true}, vmbackend.StartOptions{BootMedia: &boot})
	if len(request.Volumes) != 2 {
		t.Fatalf("volumes = %#v", request.Volumes)
	}
	want := []string{domain.MediaVolumeSerial("bmc", "target", 0), domain.MediaVolumeSerial("bmc", "target", 1)}
	if got := []string{request.Volumes[0].Serial, request.Volumes[1].Serial}; !reflect.DeepEqual(got, want) || got[0] == got[1] {
		t.Fatalf("media serials = %v, want distinct %v", got, want)
	}
	if request.BootOnceVolumeID != "config" {
		t.Fatalf("boot media = %q", request.BootOnceVolumeID)
	}
}

func TestLaunchRecordsIndependentOrderedVolumeAttachments(t *testing.T) {
	client := qemudry.New(t.TempDir())
	backend := NewWithClient(client)
	machine := mediaBootMachine()
	machine.BootSetting = nil
	machine.Arch = "x86_64"
	machine.CPUs, machine.MemoryMiB = 1, 512
	machine.Volumes = append(machine.Volumes, domain.VolumeAttachment{VolumeID: "second", Path: "/second.raw", Type: domain.VolumeTypeMedia, ReadOnly: true, OwnerBMCID: "bmc", OwnerTargetID: "target", MediaSlot: 1})
	prepared, err := backend.PrepareStart(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	machine.Runtime = prepared
	started, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, runtime := range []*domain.Runtime{prepared, started} {
		if runtime.VolumeAttachments == nil || !reflect.DeepEqual(runtime.VolumeAttachments.Volumes, machine.Volumes) {
			t.Fatalf("launch record=%+v", runtime.VolumeAttachments)
		}
	}
	machine.Volumes[0].MediaSlot = 7
	for _, runtime := range []*domain.Runtime{prepared, started} {
		if runtime.VolumeAttachments.Volumes[0].MediaSlot != 0 {
			t.Fatal("desired mutation changed launch evidence")
		}
	}
}
