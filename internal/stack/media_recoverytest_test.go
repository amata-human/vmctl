// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package stack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

type stackMediaRecoveryRuntime struct {
	*recordingRuntime
	machines lifecycle.MachineService
}

func (r *stackMediaRecoveryRuntime) KillMachine(ctx context.Context, target string) (domain.Machine, error) {
	return r.machines.Kill(ctx, target)
}

func (r *stackMediaRecoveryRuntime) UpdateMachineNetworks(ctx context.Context, target, stack string, expected, desired []domain.MachineNIC) (domain.Machine, error) {
	return r.machines.UpdateStackNetworks(ctx, target, stack, expected, desired)
}

func (r *stackMediaRecoveryRuntime) StartMachine(ctx context.Context, target string, wait bool, accelerator acceleration.Policy) (domain.Machine, error) {
	return r.machines.Start(ctx, target, backend.StartOptions{WaitForCloudInit: wait, Accelerator: accelerator})
}

type stackMediaRecoveryFixture struct {
	store    *state.Store
	qemu     *qemudry.Client
	before   domain.Machine
	volume   domain.Volume
	payload  []byte
	config   Config
	resolved ResolvedMachine
}

func newStackMediaRecoveryFixture(t *testing.T) *stackMediaRecoveryFixture {
	t.Helper()
	f := &stackMediaRecoveryFixture{store: state.MustNew(t.TempDir()), qemu: qemudry.New(t.TempDir()), payload: []byte("retained BMC firmware media")}
	t.Cleanup(func() {
		if err := f.store.Close(); err != nil {
			t.Error(err)
		}
	})
	admin := domain.MachineNIC{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"}
	fabric := domain.MachineNIC{AttachmentID: "fabric-id", Slot: 1, NetworkID: "fabric-id", NetworkName: "fabric", MAC: "02:00:00:00:00:02"}
	for _, network := range []domain.Network{{ID: "admin-id", Name: "admin", Bridge: "vmbadmin"}, {ID: "fabric-id", Name: "fabric", Bridge: "vmbfabric"}} {
		if err := f.store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	machine := matchingStackMachine(domain.MachineStopped, []domain.MachineNIC{admin})
	machine.Arch, machine.DiskPath = "aarch64", "/retained/disk.qcow2"
	for _, current := range []domain.Machine{machine, {ID: "bmc-id", Name: "bmc", State: domain.MachineStopped}} {
		if err := f.store.Add(t.Context(), current); err != nil {
			t.Fatal(err)
		}
	}
	binding := domain.PowerBinding{BMCMachineID: "bmc-id", TargetMachineID: machine.ID}
	if err := f.store.ConfigurePowerBinding(t.Context(), binding.BMCMachineID, binding.TargetMachineID, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	service := media.NewService(f.store)
	service.NewID = func() (string, error) { return "aa000000-0000-4000-8000-000000000033", nil }
	digest := sha256.Sum256(f.payload)
	volume, err := service.Create(t.Context(), binding, int64(len(f.payload)), hex.EncodeToString(digest[:]), bytes.NewReader(f.payload))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Insert(t.Context(), binding, volume.ID); err != nil {
		t.Fatal(err)
	}
	f.volume = volume
	if _, err := f.runtime().StartMachine(t.Context(), machine.ID, false, acceleration.KVM); err != nil {
		t.Fatal(err)
	}
	f.before, err = f.store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.config = Config{Name: "demo", VMs: map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "admin"}, {Network: "fabric"}}}}}
	f.resolved = matchingResolvedStackMachine(f.before, []domain.MachineNIC{admin, fabric})
	f.resolved.Accelerator = acceleration.KVM
	return f
}

func (f *stackMediaRecoveryFixture) runtime() *stackMediaRecoveryRuntime {
	return &stackMediaRecoveryRuntime{recordingRuntime: &recordingRuntime{}, machines: lifecycle.NewMachineService(f.store, nil, qemubackend.NewWithClient(f.qemu), nil)}
}

func (f *stackMediaRecoveryFixture) up(ctx context.Context) error {
	service := NewStackService(f.store, f.runtime())
	targets, err := service.ResolveUp(ctx, f.config)
	if err != nil {
		return err
	}
	_, err = service.Up(ctx, f.config, targets, UpRequest{
		Config: f.config, Machines: map[string]ResolvedMachine{"node": f.resolved},
		RestartAuthorized: true, ForceRestart: true,
	})
	return err
}

func TestStackMediaSurvivesRecoveryAtEveryNICUpdateAction(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		mode := "failure"
		if cancel {
			mode = "cancellation"
		}
		t.Run(mode, func(t *testing.T) {
			recoverymatrix.Exercise(t, recoverymatrix.Scenario[*stackMediaRecoveryFixture]{
				New: newStackMediaRecoveryFixture,
				Run: func(ctx context.Context, f *stackMediaRecoveryFixture) error { return f.up(ctx) },
				BeforeRecover: func(t *testing.T, f *stackMediaRecoveryFixture) {
					directory := f.store.Dir()
					if err := f.store.Close(); err != nil {
						t.Fatal(err)
					}
					store, err := state.New(directory)
					if err != nil {
						t.Fatal(err)
					}
					f.store = store
				},
				Recover: func(ctx context.Context, f *stackMediaRecoveryFixture) error {
					recovery := lifecycle.NewMachineService(f.store, nil, qemubackend.NewWithClient(f.qemu), nil)
					if err := recovery.Recover(ctx, f.before.ID); err != nil {
						return err
					}
					return f.up(ctx)
				},
				Verify: func(t *testing.T, f *stackMediaRecoveryFixture) {
					machine, err := f.store.Resolve(t.Context(), f.before.ID)
					if err != nil {
						t.Fatal(err)
					}
					if machine.State != domain.MachineRunning || machine.DiskPath != f.before.DiskPath ||
						!reflect.DeepEqual(machine.Volumes, f.before.Volumes) || !reflect.DeepEqual(machine.NICs, f.resolved.Spec.NICs) {
						t.Fatalf("recovered stack changed retained media/disk or failed NIC update: %#v", machine)
					}
					volume, err := f.store.ResolveVolume(t.Context(), f.volume.ID)
					if err != nil {
						t.Fatal(err)
					}
					if volume.AttachedMachineID != machine.ID || volume.OwnerBMCMachineID != "bmc-id" ||
						volume.OwnerTargetID != machine.ID || volume.ContentSHA256 != f.volume.ContentSHA256 {
						t.Fatalf("media ownership or content changed after recovery: %#v", volume)
					}
					contents, err := os.ReadFile(volume.Path)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(contents, f.payload) {
						t.Fatal("recovery changed media bytes")
					}
					runtime, exists := f.qemu.Machines()[machine.ID]
					wantVolumes := []toolqemu.Volume{{ID: volume.ID, Path: volume.Path, Serial: domain.MediaVolumeSerial("bmc-id", machine.ID, 0), ReadOnly: true, Media: true}}
					if !exists || runtime.State != toolqemu.RuntimeRunning || machine.Runtime == nil ||
						machine.Runtime.Generation != runtime.Runtime.Generation || !reflect.DeepEqual(runtime.Request.Volumes, wantVolumes) {
						t.Fatalf("recovered runtime lost its media device: %#v", runtime)
					}
				},
				CancelAtActions: cancel,
				AttemptTimeout:  5 * time.Second,
			})
		})
	}
}
