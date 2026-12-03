// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackNICAdditionRecyclesWhenLivePortsAreOccupied(t *testing.T) {
	admin := domain.MachineNIC{AttachmentID: "admin-id", NetworkID: "admin-id", NetworkName: "admin"}
	data := domain.MachineNIC{AttachmentID: "data-id", NetworkID: "data-id", NetworkName: "data"}
	machine := domain.Machine{Name: "node", State: domain.MachineRunning, NICs: []domain.MachineNIC{admin}, Runtime: &domain.Runtime{NetworkTopologyVersion: 2, Hardware: &pciplan.Layout{
		Version: 1, Buses: []pciplan.Bus{{Number: 1}, {Number: 2, Dormant: true}},
		Devices: []pciplan.Assignment{{ID: "nic:admin-id", Address: pciplan.Address{Bus: 1}}},
	}}}
	plan, err := planStackMachineNICs(machinespec.ResolvedMachineSpec{NICs: []domain.MachineNIC{admin, data}}, machine)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.recycle {
		t.Fatal("addition requiring a dormant PCI port must recycle the guest")
	}
	machine.Runtime.Hardware.Buses[1].Dormant = false
	plan, err = planStackMachineNICs(machinespec.ResolvedMachineSpec{NICs: []domain.MachineNIC{admin, data}}, machine)
	if err != nil {
		t.Fatal(err)
	}
	if plan.recycle {
		t.Fatal("existing spare PCI port should allow live attachment")
	}
}

type recordingRuntime struct {
	store            *state.Store
	events           []string
	accelerators     []acceleration.Policy
	resources        []MachineResources
	createStopped    bool
	createNetworkErr error
	stopErr          error
	preflightErr     map[string]error
	ensureErr        map[string]error
}

func (r *recordingRuntime) CreateNetwork(_ context.Context, network domain.Network) error {
	r.events = append(r.events, "create-network:"+network.Name)
	return r.createNetworkErr
}
func (r *recordingRuntime) EnsureVolume(_ context.Context, volume domain.Volume) (domain.Volume, error) {
	r.events = append(r.events, "ensure-volume:"+volume.Name)
	volume.Phase = domain.VolumeReady
	return volume, nil
}
func (r *recordingRuntime) DestroyVolume(ctx context.Context, target string) (domain.Volume, error) {
	r.events = append(r.events, "destroy-volume:"+target)
	if r.store != nil {
		volume, err := r.store.BeginVolumeRemoval(ctx, target)
		if err != nil {
			return domain.Volume{}, err
		}
		return volume, r.store.RemoveDeletingVolume(ctx, volume.ID)
	}
	return domain.Volume{ID: target}, nil
}
func (r *recordingRuntime) PreflightNetworkLink(_ context.Context, network domain.Network, externalInterface, _, _ string) error {
	r.events = append(r.events, "preflight-link:"+network.Name+":"+externalInterface)
	return r.preflightErr[externalInterface]
}
func (r *recordingRuntime) EnsureNetworkLink(_ context.Context, network domain.Network, externalInterface, _, _ string) (domain.NetworkLink, error) {
	r.events = append(r.events, "ensure-link:"+network.Name+":"+externalInterface)
	if err := r.ensureErr[externalInterface]; err != nil {
		return domain.NetworkLink{}, err
	}
	return domain.NetworkLink{ID: "link-" + network.ID, NetworkID: network.ID, ExternalInterface: externalInterface}, nil
}
func (r *recordingRuntime) RemoveNetworkLink(ctx context.Context, network domain.Network, _ string, _ DownOptions) error {
	r.events = append(r.events, "remove-link:"+network.Name)
	if r.store != nil {
		link, err := r.store.NetworkLink(ctx, network.ID)
		if err != nil {
			return err
		}
		return r.store.RemoveNetworkLink(ctx, link.ID)
	}
	return nil
}
func (r *recordingRuntime) CreateMachine(_ context.Context, machine ResolvedMachine) (domain.Machine, error) {
	r.events = append(r.events, "create-machine:"+machine.Spec.Name)
	if r.createStopped {
		return domain.Machine{ID: machine.Spec.ID, Name: machine.Spec.Name, State: domain.MachineStopped}, nil
	}
	return domain.Machine{ID: machine.Spec.ID, Name: machine.Spec.Name, State: domain.MachineRunning}, nil
}
func (r *recordingRuntime) ConfigurePowerBinding(_ context.Context, bmcMachineID, targetMachineID string) error {
	if targetMachineID != "" {
		r.events = append(r.events, "power-binding:"+bmcMachineID+":"+targetMachineID)
	}
	return nil
}
func (r *recordingRuntime) AttachMachineNetwork(_ context.Context, target, _ string, nic domain.MachineNIC) (domain.Machine, error) {
	r.events = append(r.events, "attach-network:"+target+":"+nic.NetworkName)
	return domain.Machine{ID: target, State: domain.MachineRunning}, nil
}
func (r *recordingRuntime) UpdateMachineBootOrder(ctx context.Context, target, stack string, expected, desired []string) (domain.Machine, error) {
	r.events = append(r.events, "update-boot-order:"+target)
	return lifecycle.NewMachineService(r.store, nil, nil, nil).UpdateStackBootOrder(ctx, target, stack, expected, desired)
}
func (r *recordingRuntime) UpdateMachineResources(_ context.Context, target, _ string, _, desired MachineResources) (domain.Machine, error) {
	r.events = append(r.events, fmt.Sprintf("update-resources:%s:%d:%d", target, desired.CPUs, desired.MemoryMiB))
	r.resources = append(r.resources, desired)
	return domain.Machine{ID: target, State: domain.MachineStopped, MachineType: desired.MachineType, CPUs: desired.CPUs, MemoryMiB: desired.MemoryMiB, HugetlbBacked: desired.HugetlbBacked, MemoryMergeDisabled: desired.MemoryMergeDisabled, TPM: desired.TPM}, nil
}
func (r *recordingRuntime) UpdateMachineNetworks(_ context.Context, target, _ string, _, desired []domain.MachineNIC) (domain.Machine, error) {
	names := make([]string, 0, len(desired))
	for _, nic := range desired {
		names = append(names, nic.NetworkName)
	}
	r.events = append(r.events, "update-networks:"+target+":"+strings.Join(names, ","))
	return domain.Machine{ID: target, State: domain.MachineStopped, NICs: append([]domain.MachineNIC(nil), desired...)}, nil
}
func (r *recordingRuntime) StartMachine(_ context.Context, target string, _ bool, accelerator acceleration.Policy) (domain.Machine, error) {
	r.events = append(r.events, "start:"+target)
	r.accelerators = append(r.accelerators, accelerator)
	return domain.Machine{ID: target, State: domain.MachineRunning}, nil
}
func (r *recordingRuntime) WaitMachineReady(_ context.Context, target, _ string) error {
	r.events = append(r.events, "wait:"+target)
	return nil
}
func (r *recordingRuntime) StopMachine(ctx context.Context, target string) (domain.Machine, error) {
	r.events = append(r.events, "stop:"+target)
	if r.store != nil && r.stopErr == nil {
		return r.store.Update(ctx, target, func(m *domain.Machine) error {
			m.State = domain.MachineStopped
			m.Runtime = nil
			m.BootIntent = nil
			return nil
		})
	}
	return domain.Machine{ID: target, State: domain.MachineStopped}, r.stopErr
}
func (r *recordingRuntime) KillMachine(ctx context.Context, target string) (domain.Machine, error) {
	r.events = append(r.events, "kill:"+target)
	if r.store != nil {
		return r.store.Update(ctx, target, func(m *domain.Machine) error {
			m.State = domain.MachineStopped
			m.Runtime = nil
			m.BootIntent = nil
			return nil
		})
	}
	return domain.Machine{ID: target, State: domain.MachineStopped}, nil
}
func (r *recordingRuntime) DestroyMachine(ctx context.Context, target string) (domain.Machine, error) {
	r.events = append(r.events, "destroy-machine:"+target)
	if r.store != nil {
		return r.store.Remove(ctx, target)
	}
	return domain.Machine{ID: target}, nil
}
func (r *recordingRuntime) DestroyNetwork(ctx context.Context, network domain.Network, _ DownOptions) error {
	r.events = append(r.events, "destroy-network:"+network.Name)
	if r.store != nil {
		_, err := r.store.RemoveNetwork(ctx, network.ID)
		return err
	}
	return nil
}
func (r *recordingRuntime) InspectNetworkExports(_ context.Context, config Config) error {
	r.events = append(r.events, "inspect-exports:"+config.Name)
	return nil
}

func TestStackUpCreatesResourcesInOrder(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "network-id", "machine-id")
	config := Config{
		Name: "demo", Source: "/work/vm.yaml", SourceDigest: "manifest-digest",
		Networks: map[string]NetworkConfig{"lab": {MTU: 1500}},
		VMs:      map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "lab"}}}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := resolvedStackMachine("machine-id", "node", "demo", "sensitive-value")
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	want := []string{"create-network:lab", "create-machine:node", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
	registration, err := store.StackRegistration(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if registration.Source != config.Source || registration.SourceDigest != config.SourceDigest ||
		!reflect.DeepEqual(registration.MachineOrder, []string{"node"}) || !registration.CreatedAt.Equal(time.Unix(1, 0)) {
		t.Fatalf("stack registration = %#v", registration)
	}
}

func TestStackUpCreatesNamedVolumeBeforeAttachedMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "volume-id", "machine-id")
	config := Config{
		Version: FormatVersionV4, Name: "demo", Source: "/work/vm.yaml", SourceDigest: "manifest-digest",
		Volumes: map[string]VolumeConfig{"data": {Size: "1GiB"}},
		VMs:     map[string]VMConfig{"node": {Volumes: []VMVolumeConfig{{Source: "data"}}}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	volume, ok := targets.Volume("data")
	if !ok || volume.Name != "demo/data" || volume.SizeBytes != 1<<30 ||
		volume.Path != filepath.Join(store.Dir(), "volumes", "volume-id", "disk.raw") {
		t.Fatalf("resolved volume = %#v, %t", volume, ok)
	}
	resolved := resolvedStackMachine("machine-id", "node", "demo", "")
	resolved.Volumes = []domain.VolumeAttachment{{VolumeID: volume.ID}}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	want := []string{"ensure-volume:demo/data", "create-machine:node", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackDownRetainsVolumesUnlessExplicitlyRequested(t *testing.T) {
	store := state.MustNew(t.TempDir())
	volume := domain.Volume{
		ID: "volume-id", Name: "demo/data", Path: filepath.Join(store.Dir(), "volumes", "volume-id", "disk.raw"),
		SizeBytes: 1 << 30, Phase: domain.VolumeReady, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	if _, err := service.Down(t.Context(), Config{Name: "demo"}, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("ordinary down changed volume runtime: %#v", runtime.events)
	}
	if _, err := service.Down(t.Context(), Config{Name: "demo"}, DownOptions{RemoveVolumes: true}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"destroy-volume:volume-id"}; !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackDownDeletesVolumeAfterItsAttachedMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	volume := domain.Volume{
		ID: "volume-id", Name: "demo/data", Path: filepath.Join(store.Dir(), "volumes", "volume-id", "disk.raw"),
		SizeBytes: 1 << 30, Phase: domain.VolumeReady, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineStopped, Stack: "demo",
		Volumes: []domain.VolumeAttachment{{VolumeID: volume.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {}}}
	if _, err := service.Down(t.Context(), config, DownOptions{RemoveVolumes: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{"destroy-machine:machine-id", "destroy-volume:volume-id"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackUpRejectsNamedVolumeSizeDrift(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.AddVolume(t.Context(), domain.Volume{
		ID: "volume-id", Name: "demo/data", Path: filepath.Join(store.Dir(), "volumes", "volume-id", "disk.raw"),
		SizeBytes: 1 << 30, Phase: domain.VolumeReady, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	service := NewStackService(store, &recordingRuntime{})
	_, err := service.ResolveUp(t.Context(), Config{
		Version: FormatVersionV4, Name: "demo",
		Volumes: map[string]VolumeConfig{"data": {Size: "2GiB"}},
	})
	if err == nil || !strings.Contains(err.Error(), "stack volume size changed") {
		t.Fatalf("ResolveUp error = %v, want volume size drift", err)
	}
}

func TestStackUpRevalidatesReadyNamedVolumeStorage(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.AddVolume(t.Context(), domain.Volume{
		ID: "volume-id", Name: "demo/data", Path: filepath.Join(store.Dir(), "volumes", "volume-id", "disk.raw"),
		SizeBytes: 1 << 30, Phase: domain.VolumeReady, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{
		Version: FormatVersionV4, Name: "demo",
		Volumes: map[string]VolumeConfig{"data": {Size: "1GiB"}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"ensure-volume:demo/data", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackUpRetainsRegistrationWhenResourceApplyFails(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{createNetworkErr: errors.New("create failed")}
	service := deterministicStackService(store, runtime, "network-id")
	config := Config{
		Name: "demo", Source: "/work/vm.yaml", SourceDigest: "manifest-digest",
		Networks: map[string]NetworkConfig{"lab": {MTU: 1500}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{}}); err == nil {
		t.Fatal("stack up succeeded despite network apply failure")
	}
	registration, err := store.StackRegistration(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if registration.Source != config.Source || registration.SourceDigest != config.SourceDigest {
		t.Fatalf("registration after failed apply = %#v", registration)
	}
}

func TestStackUpPreflightsEveryLinkBeforeCreatingNetworksAndEnsuresLinksBeforeMachines(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "admin-id", "fabric-id", "machine-id")
	config := Config{
		Version: FormatVersionV3, Name: "demo", Source: "/work/vm.yaml",
		Networks: map[string]NetworkConfig{
			"admin":  {MTU: 1500, Link: &NetworkLinkConfig{Interface: "admin0"}},
			"fabric": {MTU: 1500, Link: &NetworkLinkConfig{Interface: "fabric0"}},
		},
		VMs: map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "admin"}}}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolvedStackMachine("machine-id", "node", "demo", "")}}
	result, err := service.Up(t.Context(), config, targets, request)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"preflight-link:admin:admin0", "preflight-link:fabric:fabric0",
		"create-network:admin", "create-network:fabric",
		"ensure-link:admin:admin0", "ensure-link:fabric:fabric0",
		"create-machine:node", "inspect-exports:demo",
	}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
	wantIDs := []string{"admin-id", "fabric-id", "link-admin-id", "link-fabric-id", "machine-id"}
	if !reflect.DeepEqual(result.ResourceIDs, wantIDs) {
		t.Fatalf("resource IDs = %#v, want %#v", result.ResourceIDs, wantIDs)
	}
}

func TestStackUpLinkPreflightFailureOccursBeforeAnyResourceMutation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{preflightErr: map[string]error{"fabric0": errors.New("fabric target is unavailable")}}
	service := deterministicStackService(store, runtime, "admin-id", "fabric-id")
	config := Config{Version: FormatVersionV3, Name: "demo", Networks: map[string]NetworkConfig{
		"admin":  {MTU: 1500, Link: &NetworkLinkConfig{Interface: "admin0"}},
		"fabric": {MTU: 1500, Link: &NetworkLinkConfig{Interface: "fabric0"}},
	}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{}}); err == nil || !strings.Contains(err.Error(), "fabric target") {
		t.Fatalf("Up() error = %v", err)
	}
	want := []string{"preflight-link:admin:admin0", "preflight-link:fabric:fabric0"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want preflight only %#v", runtime.events, want)
	}
}

func TestStackUpLinkFailureCompensatesNewLinksAndNetworks(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{ensureErr: map[string]error{"fabric0": errors.New("fabric link failed")}}
	service := deterministicStackService(store, runtime, "admin-id", "fabric-id")
	config := Config{Version: FormatVersionV3, Name: "demo", Source: "/work/vm.yaml", Networks: map[string]NetworkConfig{
		"admin":  {MTU: 1500, Link: &NetworkLinkConfig{Interface: "admin0"}},
		"fabric": {MTU: 1500, Link: &NetworkLinkConfig{Interface: "fabric0"}},
	}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{}}); err == nil || !strings.Contains(err.Error(), "fabric link failed") {
		t.Fatalf("Up() error = %v", err)
	}
	want := []string{
		"preflight-link:admin:admin0", "preflight-link:fabric:fabric0",
		"create-network:admin", "create-network:fabric",
		"ensure-link:admin:admin0", "ensure-link:fabric:fabric0",
		"remove-link:admin", "destroy-network:fabric", "destroy-network:admin",
	}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want compensated order %#v", runtime.events, want)
	}
}

func TestStackResolveUpRequiresDownBeforeAddingOrRemovingLinkOnExistingNetwork(t *testing.T) {
	for _, test := range []struct {
		name       string
		configured *NetworkLinkConfig
		saved      *domain.NetworkLink
		want       string
	}{
		{name: "add", configured: &NetworkLinkConfig{Interface: "admin0"}, want: "stack network link configuration changed\n  network: admin\n  change: the existing stack network has no saved link\n  hint: run 'vm stack down' before changing managed network link intent"},
		{name: "remove", saved: &domain.NetworkLink{ID: "link-id", NetworkID: "network-id", ExternalInterface: "admin0", MTU: 1500, OwnerStack: "demo"}, want: "stack network link configuration changed\n  network: admin\n  change: the stack no longer declares its saved link\n  saved interface: admin0\n  hint: run 'vm stack down' before changing managed network link intent"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			network := domain.Network{ID: "network-id", Name: "admin", Bridge: "vmbadmin", MTU: 1500, Stack: "demo"}
			if err := store.AddNetwork(t.Context(), network); err != nil {
				t.Fatal(err)
			}
			if test.saved != nil {
				now := time.Now().UTC()
				test.saved.DesiredState = domain.NetworkLinkPresent
				test.saved.OperationState = domain.NetworkLinkReady
				test.saved.CreatedAt, test.saved.UpdatedAt = now, now
				if err := store.AddNetworkLink(t.Context(), *test.saved); err != nil {
					t.Fatal(err)
				}
			}
			service := NewStackService(store, &recordingRuntime{})
			_, err := service.ResolveUp(t.Context(), Config{Version: FormatVersionV3, Name: "demo", Networks: map[string]NetworkConfig{"admin": {MTU: 1500, Link: test.configured}}})
			if err == nil || err.Error() != test.want {
				t.Fatalf("ResolveUp() error = %q, want %q", err, test.want)
			}
		})
	}
}

func TestStackUpConfiguresPowerBindingBeforeStartingBMC(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{createStopped: true}
	service := deterministicStackService(store, runtime, "bmc-id", "host-id")
	config := Config{Name: "demo", VMs: map[string]VMConfig{
		"host": {Image: "base"},
		"bmc":  {Image: "base", PowerTarget: "host"},
	}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{
		"host": resolvedStackMachine("host-id", "host", "demo", ""),
		"bmc":  resolvedStackMachine("bmc-id", "bmc", "demo", ""),
	}}
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"create-machine:host", "start:host-id",
		"create-machine:bmc", "power-binding:bmc-id:host-id", "start:bmc-id",
		"inspect-exports:demo",
	}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackUpRejectsMachineDriftBeforeCreatingNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	existing := domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped,
		Image: "base",
	}
	if err := store.Add(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "network-id")
	config := Config{
		Name:     "demo",
		Networks: map[string]NetworkConfig{"lab": {MTU: 1500}},
		VMs:      map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "lab"}}}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := resolvedStackMachine("machine-id", "node", "demo", "")
	resolved.Spec.Image.Tag = "changed"
	_, err = service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}})
	if err == nil || !strings.Contains(err.Error(), "stack machine configuration changed") {
		t.Fatalf("Up error = %v", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("failed operation caused runtime effects: %#v", runtime.events)
	}
	if networks, listErr := store.ListNetworks(t.Context()); listErr != nil || len(networks) != 0 {
		t.Fatalf("networks after failed operation = %#v, %v", networks, listErr)
	}
}

func TestStackUpHotAttachesAppendedNetworkWithoutRestart(t *testing.T) {
	store := state.MustNew(t.TempDir())
	admin := domain.MachineNIC{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"}
	data := domain.MachineNIC{AttachmentID: "data-id", NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02"}
	machine := matchingStackMachine(domain.MachineRunning, []domain.MachineNIC{admin})
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot", NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: stackTestHardware(t, machine.NICs), NICs: []domain.RuntimeNIC{{AttachmentID: admin.AttachmentID, Slot: admin.Slot, NetworkID: admin.NetworkID, Phase: domain.RuntimeNICAttached}}}
	for _, network := range []domain.Network{{ID: "admin-id", Name: "admin", Bridge: "vmbadmin"}, {ID: "data-id", Name: "data", Bridge: "vmbdata"}} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "admin"}, {Network: "data"}}}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, []domain.MachineNIC{admin, data})
	result, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}})
	if err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"attach-network:machine-id:data", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) || !reflect.DeepEqual(result.ResourceIDs, []string{"machine-id"}) {
		t.Fatalf("events/result = %#v/%#v, want %#v/machine ID", runtime.events, result.ResourceIDs, wantEvents)
	}
}

func TestStackUpRemovalRequiresAuthorizationThenRecyclesOnce(t *testing.T) {
	for _, test := range []struct {
		name  string
		force bool
		first string
	}{{name: "graceful", first: "stop:machine-id"}, {name: "forced", force: true, first: "kill:machine-id"}} {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			admin := domain.MachineNIC{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"}
			data := domain.MachineNIC{AttachmentID: "data-id", Slot: 1, NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02"}
			machine := matchingStackMachine(domain.MachineRunning, []domain.MachineNIC{admin, data})
			machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot", NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: stackTestHardware(t, machine.NICs)}
			for _, network := range []domain.Network{{ID: "admin-id", Name: "admin", Bridge: "vmbadmin"}, {ID: "data-id", Name: "data", Bridge: "vmbdata"}} {
				if err := store.AddNetwork(t.Context(), network); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			runtime := &recordingRuntime{}
			service := NewStackService(store, runtime)
			config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "admin"}}}}}
			targets, err := service.ResolveUp(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			resolved := matchingResolvedStackMachine(machine, []domain.MachineNIC{admin})
			request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
			if test.force {
				request.RestartAuthorized, request.ForceRestart = true, true
			} else {
				_, err = service.Up(t.Context(), config, targets, request)
				var restart *GuestRestartRequiredError
				if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
					t.Fatalf("authorization error = %#v, want node restart", err)
				}
				if len(runtime.events) != 0 {
					t.Fatalf("authorization failure caused effects: %#v", runtime.events)
				}
				request.RestartAuthorized = true
			}
			if _, err := service.Up(t.Context(), config, targets, request); err != nil {
				t.Fatal(err)
			}
			want := []string{test.first, "update-networks:machine-id:admin", "start:machine-id", "inspect-exports:demo"}
			if !reflect.DeepEqual(runtime.events, want) {
				t.Fatalf("events = %#v, want one recycle %#v", runtime.events, want)
			}
		})
	}
}

func TestStackUpAcceleratorChangeRequiresAuthorizationThenRecycles(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.Runtime = &domain.Runtime{Accelerator: acceleration.TCG, QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Accelerator = acceleration.KVM
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
		t.Fatalf("authorization error = %#v, want node restart", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("authorization failure caused effects: %#v", runtime.events)
	}
	request.RestartAuthorized = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop:machine-id", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) || !reflect.DeepEqual(runtime.accelerators, []acceleration.Policy{acceleration.KVM}) {
		t.Fatalf("events/accelerators = %#v/%#v, want %#v/KVM", runtime.events, runtime.accelerators, wantEvents)
	}
}

func TestStackUpRunningResourceChangeRequiresAuthorizationThenRecyclesOnce(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {CPUs: 8, MemoryMiB: 16384}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.CPUs = 8
	resolved.Spec.MemoryMiB = 16384
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
		t.Fatalf("authorization error = %#v, want node restart", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("authorization failure caused effects: %#v", runtime.events)
	}

	request.RestartAuthorized = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop:machine-id", "update-resources:machine-id:8:16384", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want one recycle %#v", runtime.events, wantEvents)
	}
	if want := []MachineResources{{CPUs: 8, MemoryMiB: 16384}}; !reflect.DeepEqual(runtime.resources, want) {
		t.Fatalf("resource updates = %#v, want %#v", runtime.resources, want)
	}
}

func TestStackUpStoppedResourceChangeUpdatesBeforeStartWithoutAuthorization(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineStopped, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {CPUs: 4, MemoryMiB: 4096}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.CPUs = 4
	resolved.Spec.MemoryMiB = 4096
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"update-resources:machine-id:4:4096", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want %#v", runtime.events, wantEvents)
	}
}

func TestStackUpImmutableDriftStillRejectsRestartMutableChangesBeforeMutation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	machine.Firmware = "/old/firmware"
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {CPUs: 4, Firmware: "/new/firmware"}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.CPUs = 4
	resolved.Spec.Firmware = "/new/firmware"
	_, err = service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}})
	if err == nil || !strings.Contains(err.Error(), "changed field: firmware") {
		t.Fatalf("Up() error = %v, want immutable firmware drift", err)
	}
	var restart *GuestRestartRequiredError
	if errors.As(err, &restart) {
		t.Fatalf("immutable drift returned restart authorization: %#v", restart)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("immutable drift caused effects: %#v", runtime.events)
	}
}

func TestStackUpRejectsInvalidResolvedAcceleratorBeforeMutation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "machine-id")
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := resolvedStackMachine("machine-id", "node", "demo", "")
	resolved.Accelerator = acceleration.Policy("hvf")
	_, err = service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}})
	if !errors.Is(err, acceleration.ErrInvalidPolicy) {
		t.Fatalf("Up error = %v, want invalid accelerator policy", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("invalid accelerator caused effects: %#v", runtime.events)
	}
}

func TestStackUpTreatsMissingSavedAcceleratorAsAuto(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	if _, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runtime.events, []string{"inspect-exports:demo"}) {
		t.Fatalf("automatic accelerator caused a restart: %#v", runtime.events)
	}
}

func TestStackUpNICPlannerKeepsMembershipRulesNarrow(t *testing.T) {
	admin := domain.MachineNIC{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"}
	data := domain.MachineNIC{AttachmentID: "data-id", Slot: 2, NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02"}
	machine := matchingStackMachine(domain.MachineRunning, []domain.MachineNIC{admin, data})
	machine.Runtime = &domain.Runtime{NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: stackTestHardware(t, machine.NICs)}

	appendNIC := domain.MachineNIC{NetworkID: "storage-id", NetworkName: "storage", MAC: "02:00:00:00:00:03"}
	plan, err := planStackMachineNICs(matchingResolvedStackMachine(machine, []domain.MachineNIC{admin, data, appendNIC}).Spec, machine)
	if err != nil || !plan.membershipChanged || plan.recycle || len(plan.additions) != 1 || plan.additions[0].Slot != 1 {
		t.Fatalf("append plan = %#v, err=%v", plan, err)
	}

	for _, desired := range [][]domain.MachineNIC{{admin, appendNIC, data}, {data, admin}} {
		plan, err := planStackMachineNICs(matchingResolvedStackMachine(machine, desired).Spec, machine)
		if err != nil {
			t.Fatal(err)
		}
		for _, nic := range plan.desired {
			if nic.NetworkID == admin.NetworkID && nic.Slot != 0 || nic.NetworkID == data.NetworkID && nic.Slot != 2 {
				t.Fatalf("retained NIC moved: %+v", nic)
			}
		}
	}

	for _, test := range []struct {
		name    string
		desired []domain.MachineNIC
		want    string
	}{
		{name: "change MAC", desired: []domain.MachineNIC{admin, {NetworkID: data.NetworkID, NetworkName: data.NetworkName, MAC: "02:00:00:00:00:ff"}}, want: "MAC, or IP"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := planStackMachineNICs(matchingResolvedStackMachine(machine, test.desired).Spec, machine)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("plan error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestStackUpRejectsInconsistentResolvedInputBeforeCreatingNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "network-id", "machine-id")
	config := Config{
		Name:     "demo",
		Networks: map[string]NetworkConfig{"lab": {MTU: 1500}},
		VMs:      map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "lab"}}}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{
		"node": resolvedStackMachine("machine-id", "node", "demo", ""),
	}}
	delete(request.Machines, "node")
	if _, err := service.Up(t.Context(), config, targets, request); err == nil {
		t.Fatal("Up unexpectedly succeeded")
	}
	if len(runtime.events) != 0 {
		t.Fatalf("invalid resolved input caused effects: %#v", runtime.events)
	}
}

func TestStackUpRejectsConcurrentMachineBeforeCreatingNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "network-id", "machine-id")
	config := Config{
		Name:     "demo",
		Networks: map[string]NetworkConfig{"lab": {MTU: 1500}},
		VMs:      map[string]VMConfig{"node": {NICs: []NICConfig{{Network: "lab"}}}},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{
		"node": resolvedStackMachine("machine-id", "node", "demo", ""),
	}}
	if err := store.Add(t.Context(), domain.Machine{ID: "concurrent-id", Name: "node", Stack: "other", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.Up(t.Context(), config, targets, request); !errors.Is(err, ErrStackChanged) {
		t.Fatalf("Up error = %v, want ErrStackChanged", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("concurrent change caused runtime effects: %#v", runtime.events)
	}
	if networks, err := store.ListNetworks(t.Context()); err != nil || len(networks) != 0 {
		t.Fatalf("networks after rejected operation = %#v, %v", networks, err)
	}
}

func TestStackUpRejectsConcurrentLaterNetworkBeforeCreatingEarlierNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &recordingRuntime{}
	service := deterministicStackService(store, runtime, "a-id", "b-id")
	config := Config{
		Name: "demo",
		Networks: map[string]NetworkConfig{
			"a": {MTU: 1500},
			"b": {MTU: 1500},
		},
	}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{}}
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "concurrent-id", Name: "b", Stack: "other", MTU: 1500}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.Up(t.Context(), config, targets, request); !errors.Is(err, ErrStackChanged) {
		t.Fatalf("Up error = %v, want ErrStackChanged", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("concurrent network caused runtime effects: %#v", runtime.events)
	}
	if _, err := store.ResolveNetwork(t.Context(), "a"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("earlier network lookup error = %v, want not found", err)
	}
}

func TestStackStopValidatesAllOwnershipBeforeStoppingMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "first-id", Name: "first", Stack: "other", State: domain.MachineRunning},
		{ID: "second-id", Name: "second", Stack: "demo", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{
		"first": {}, "second": {DependsOn: []string{"first"}},
	}}
	_, err := service.Stop(t.Context(), config, nil)
	if err == nil || !strings.Contains(err.Error(), "machine is owned by another stack") {
		t.Fatalf("Stop error = %v", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("ownership failure stopped a machine: %#v", runtime.events)
	}
}

func TestStackStopSkipsMachinesAlreadyStopped(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "first-id", Name: "first", Stack: "demo", State: domain.MachineRunning},
		{ID: "second-id", Name: "second", Stack: "demo", State: domain.MachineStopped},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{
		"first": {}, "second": {DependsOn: []string{"first"}},
	}}
	result, err := service.Stop(t.Context(), config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"stop:first-id"}; !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
	if want := []string{"first-id"}; !reflect.DeepEqual(result.ResourceIDs, want) {
		t.Fatalf("resource IDs = %#v, want %#v", result.ResourceIDs, want)
	}
}

func TestStackDownRejectsNetworkPairBeforeStoppingMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Stack: "demo", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: "pair-id", ProtocolVersion: 2, LocalNetworkID: network.ID, Role: domain.PairOfferer,
		PublicKey: "public", LocalAddress: "fd00::/127", RemoteAddress: "fd00::1/127",
		ListenPort: 51820, WireGuardMTU: 1380, InterfaceName: "vmppair",
		ExchangeState: domain.PairOfferPending, ApplyState: domain.PairNotApplied,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	_, err := service.Down(t.Context(), Config{
		Name:     "demo",
		Networks: map[string]NetworkConfig{"lab": {MTU: 1500}},
		VMs:      map[string]VMConfig{"node": {}},
	}, DownOptions{})
	if err == nil || !strings.Contains(err.Error(), "network cannot be deleted while it belongs to a pair") {
		t.Fatalf("Down error = %v", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("dependency failure mutated runtime: %#v", runtime.events)
	}
}

func TestStackDownUsesReverseDependencyAndNetworkNameOrder(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "first-id", Name: "first", Stack: "demo", State: domain.MachineRunning},
		{ID: "second-id", Name: "second", Stack: "demo", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []domain.Network{
		{ID: "a-id", Name: "a", Stack: "demo", MTU: 1500},
		{ID: "z-id", Name: "z", Stack: "demo", MTU: 1500},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{
		"first": {}, "second": {DependsOn: []string{"first"}},
	}, Networks: map[string]NetworkConfig{"a": {MTU: 1500}, "z": {MTU: 1500}}}
	if _, err := service.Down(t.Context(), config, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"stop:second-id", "stop:first-id",
		"destroy-machine:second-id", "destroy-machine:first-id",
		"destroy-network:z", "destroy-network:a",
	}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackDownRemovesOwnedLinksBeforeNetworks(t *testing.T) {
	store := state.MustNew(t.TempDir())
	now := time.Now().UTC()
	for _, network := range []domain.Network{
		{ID: "a-id", Name: "a", Stack: "demo", MTU: 1500},
		{ID: "z-id", Name: "z", Stack: "demo", MTU: 1500},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
		link := domain.NetworkLink{ID: "link-" + network.ID, NetworkID: network.ID, ExternalInterface: network.Name + "0", Bridge: "vml" + network.Name, MTU: 1500, OwnerStack: "demo", DesiredState: domain.NetworkLinkPresent, OperationState: domain.NetworkLinkReady, CreatedAt: now, UpdatedAt: now}
		if err := store.AddNetworkLink(t.Context(), link); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	config := Config{Version: FormatVersionV3, Name: "demo", Networks: map[string]NetworkConfig{
		"a": {MTU: 1500, Link: &NetworkLinkConfig{Interface: "a0"}},
		"z": {MTU: 1500, Link: &NetworkLinkConfig{Interface: "z0"}},
	}}
	if _, err := service.Down(t.Context(), config, DownOptions{Source: "/work/vm.yaml"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove-link:z", "remove-link:a", "destroy-network:z", "destroy-network:a"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want %#v", runtime.events, want)
	}
}

func TestStackDownRejectsForeignLinkBeforeStoppingMachines(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "admin", Stack: "demo", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	link := domain.NetworkLink{ID: "link-id", NetworkID: network.ID, ExternalInterface: "admin0", MTU: 1500, DesiredState: domain.NetworkLinkPresent, OperationState: domain.NetworkLinkReady, CreatedAt: now, UpdatedAt: now}
	if err := store.AddNetworkLink(t.Context(), link); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	_, err := service.Down(t.Context(), Config{Name: "demo", Networks: map[string]NetworkConfig{"admin": {MTU: 1500}}, VMs: map[string]VMConfig{"node": {}}}, DownOptions{})
	want := "stack network has a link owned by another workflow\n  network: admin\n  link owner: imperative\n  hint: remove the link with its owning workflow before retrying stack down"
	if err == nil || err.Error() != want {
		t.Fatalf("Down() error = %q, want %q", err, want)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("foreign link failure mutated resources: %#v", runtime.events)
	}
}

func TestStackDownRetainsOwnedResourcesMissingFromManifestByDefault(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "current-id", Name: "current", Stack: "demo", State: domain.MachineRunning},
		{ID: "retired-id", Name: "retired", Stack: "demo", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []domain.Network{
		{ID: "active-id", Name: "active", Stack: "demo", MTU: 1500},
		{ID: "retired-network-id", Name: "retired-network", Stack: "demo", MTU: 1500},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	config := Config{
		Name:     "demo",
		Networks: map[string]NetworkConfig{"active": {MTU: 1500}},
		VMs:      map[string]VMConfig{"current": {}},
	}

	result, err := service.Down(t.Context(), config, DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stop:current-id", "destroy-machine:current-id", "destroy-network:active"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want declared resources only %#v", runtime.events, want)
	}
	if want := []string{"retired"}; !reflect.DeepEqual(result.OrphanMachines, want) {
		t.Fatalf("orphan machines = %#v, want %#v", result.OrphanMachines, want)
	}
	if want := []string{"retired-network"}; !reflect.DeepEqual(result.OrphanNetworks, want) {
		t.Fatalf("orphan networks = %#v, want %#v", result.OrphanNetworks, want)
	}
}

func TestStackDownRemoveOrphansIncludesOwnedResourcesMissingFromManifest(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "current-id", Name: "current", Stack: "demo", State: domain.MachineRunning},
		{ID: "retired-id", Name: "retired", Stack: "demo", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []domain.Network{
		{ID: "active-id", Name: "active", Stack: "demo", MTU: 1500},
		{ID: "retired-network-id", Name: "retired-network", Stack: "demo", MTU: 1500},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	config := Config{
		Name:     "demo",
		Networks: map[string]NetworkConfig{"active": {MTU: 1500}},
		VMs:      map[string]VMConfig{"current": {}},
	}

	result, err := service.Down(t.Context(), config, DownOptions{RemoveOrphans: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"stop:current-id", "stop:retired-id",
		"destroy-machine:current-id", "destroy-machine:retired-id",
		"destroy-network:retired-network", "destroy-network:active",
	}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %#v, want complete owned set %#v", runtime.events, want)
	}
	if len(result.OrphanMachines) != 0 || len(result.OrphanNetworks) != 0 {
		t.Fatalf("removed resources reported as orphans: machines=%#v networks=%#v", result.OrphanMachines, result.OrphanNetworks)
	}
}

func TestStackCatalogIncludesRegisteredAndLegacyOwnedResources(t *testing.T) {
	store := state.MustNew(t.TempDir())
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{
		Name: "registered", Source: "/work/vm.yaml", SourceDigest: "digest",
		MachineOrder: []string{"worker"}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, machine := range []domain.Machine{
		{ID: "worker-id", Name: "worker", Stack: "registered", State: domain.MachineStopped},
		{ID: "legacy-z-id", Name: "z", Stack: "legacy", State: domain.MachineStopped},
		{ID: "legacy-a-id", Name: "a", Stack: "legacy", State: domain.MachineStopped},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "legacy-network-id", Name: "lab", Stack: "legacy", MTU: 1500}); err != nil {
		t.Fatal(err)
	}

	service := NewStackService(store, &recordingRuntime{})
	deployments, err := service.ListDeployments(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(deployments) != 2 || deployments[0].Registration.Name != "legacy" || deployments[1].Registration.Name != "registered" {
		t.Fatalf("stack deployments = %#v", deployments)
	}
	legacy := deployments[0]
	if legacy.Registered || len(legacy.Machines) != 2 || legacy.Machines[0].Name != "a" || len(legacy.Networks) != 1 {
		t.Fatalf("legacy stack deployment = %#v", legacy)
	}
	registered := deployments[1]
	if !registered.Registered || registered.Registration.Source != "/work/vm.yaml" || len(registered.Machines) != 1 {
		t.Fatalf("registered stack deployment = %#v", registered)
	}
}

func TestStackDownRegisteredUsesSavedOrderWithoutManifest(t *testing.T) {
	store := state.MustNew(t.TempDir())
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{
		Name: "demo", Source: "/missing/vm.yaml", SourceDigest: "digest",
		MachineOrder: []string{"database", "api"}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, machine := range []domain.Machine{
		{ID: "database-id", Name: "database", Stack: "demo", State: domain.MachineRunning},
		{ID: "api-id", Name: "api", Stack: "demo", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	if _, err := service.DownRegistered(t.Context(), "demo", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop:api-id", "stop:database-id", "destroy-machine:api-id", "destroy-machine:database-id"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("registered stack teardown events = %#v, want %#v", runtime.events, want)
	}
	if _, err := store.StackRegistration(t.Context(), "demo"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("stack registration after teardown error = %v", err)
	}
}

func TestStackDownRegisteredRetainsRegistrationAfterFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	registration := domain.StackRegistration{
		Name: "demo", Source: "/missing/vm.yaml", SourceDigest: "digest",
		MachineOrder: []string{"node"}, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.UpsertStackRegistration(t.Context(), registration); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", Stack: "demo", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	service := downTestService(store, &recordingRuntime{stopErr: errors.New("stop failed")})
	if _, err := service.DownRegistered(t.Context(), "demo", DownOptions{}); err == nil {
		t.Fatal("registered stack teardown succeeded despite stop failure")
	}
	got, err := store.StackRegistration(t.Context(), "demo")
	if err != nil || got.Source != registration.Source {
		t.Fatalf("registration after failed teardown = %#v, %v", got, err)
	}
}

func TestStackInspectMissingDeploymentIsActionable(t *testing.T) {
	service := NewStackService(state.MustNew(t.TempDir()), &recordingRuntime{})
	_, err := service.InspectDeployment(t.Context(), "missing")
	want := "stack was not found\n  stack: missing\n  hint: run 'vm stack list' to see registered and discovered stacks"
	if err == nil || err.Error() != want {
		t.Fatalf("missing stack error = %q, want %q", err, want)
	}
}

func TestStackDownExplainsRetainedOrphanNetworkDependency(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Stack: "demo", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	orphan := domain.Machine{
		ID: "orphan-id", Name: "retired", Stack: "demo", State: domain.MachineStopped,
		NICs: []domain.MachineNIC{{NetworkID: network.ID, NetworkName: network.Name}},
	}
	if err := store.Add(t.Context(), orphan); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := downTestService(store, runtime)
	config := Config{Name: "demo", Networks: map[string]NetworkConfig{"lab": {MTU: 1500}}}

	_, err := service.Down(t.Context(), config, DownOptions{})
	wantError := "network cannot be deleted while machines use it\n" +
		"  network: lab\n" +
		"  attached machines:\n" +
		"    retired\n" +
		"  retained orphan machines:\n" +
		"    retired\n" +
		"  hint: rerun stack teardown with '--remove-orphans'; detach any remaining listed machines first"
	if err == nil || err.Error() != wantError {
		t.Fatalf("Down error = %q, want %q", err, wantError)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("dependency failure mutated runtime: %#v", runtime.events)
	}

	if _, err := service.Down(t.Context(), config, DownOptions{RemoveOrphans: true}); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"destroy-machine:orphan-id", "destroy-network:lab"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want explicit orphan removal %#v", runtime.events, wantEvents)
	}
}

func deterministicStackService(store *state.Store, runtime Runtime, ids ...string) StackService {
	service := NewStackService(store, runtime)
	index := 0
	service.NewID = func() (string, error) {
		if index >= len(ids) {
			return "", errors.New("test ID sequence exhausted")
		}
		id := ids[index]
		index++
		return id, nil
	}
	service.Now = func() time.Time { return time.Unix(1, 0).UTC() }
	return service
}

func resolvedStackMachine(id, name, stackName, environmentValue string) ResolvedMachine {
	environment := map[string]string{}
	if environmentValue != "" {
		environment["TOKEN"] = environmentValue
	}
	return ResolvedMachine{
		Spec: machinespec.ResolvedMachineSpec{
			ID: id, Name: name, Stack: stackName,
			Image:       machinespec.ImageIdentity{ID: "image-id", Tag: "base", Hash: "hash"},
			Environment: environment,
		},
		Image: domain.Image{ID: "image-id", Tag: "base", Hash: "hash"},
	}
}

func matchingStackMachine(state domain.MachineState, nics []domain.MachineNIC) domain.Machine {
	return domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: state,
		Arch: "x86_64", NICs: append([]domain.MachineNIC(nil), nics...),
	}
}

func matchingResolvedStackMachine(machine domain.Machine, nics []domain.MachineNIC) ResolvedMachine {
	return ResolvedMachine{
		Spec: machinespec.ResolvedMachineSpec{
			ID: machine.ID, Name: machine.Name, Stack: machine.Stack,
			Image: machinespec.ImageIdentity{ID: machine.BackingImageID, Tag: machine.Image, Hash: machine.BackingImageHash},
			Arch:  machine.Arch, MachineType: machine.MachineType, CPUModel: machine.CPUModel,
			SMBIOSManufacturer: machine.SMBIOSManufacturer, SMBIOSProduct: machine.SMBIOSProduct, SMBIOSSerial: machine.SMBIOSSerial,
			CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, HugetlbBacked: machine.HugetlbBacked, MemoryMergeDisabled: machine.MemoryMergeDisabled, TPM: machine.TPM,
			NICModel: machine.NICModel, Firmware: machine.Firmware,
			NICs: append([]domain.MachineNIC(nil), nics...), AllowEgress: machine.AllowEgress,
			Publications: append([]domain.PortPublication(nil), machine.Publications...), Environment: machine.Env,
			BootOnceNetwork: machine.BootOnceNetwork, VsockCID: machine.VsockCID, SSHUser: machine.SSHUser,
			ImageProbes: machine.ImageProbes, ProbeOverride: machine.ProbeOverride, Probes: machine.Probes,
		},
		Image: domain.Image{ID: machine.BackingImageID, Tag: machine.Image, Hash: machine.BackingImageHash},
	}
}

// Teardown must observe catalog changes, not only successful mock calls.
func downTestService(store *state.Store, runtime *recordingRuntime) StackService {
	runtime.store = store
	return NewStackService(store, runtime)
}

func TestStackUpMachineTypeChangeRestartsWithoutRecreation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {MachineType: "virt,virtualization=on", CPUs: 2, MemoryMiB: 2048}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.MachineType = "virt,virtualization=on"
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
		t.Fatalf("authorization error = %#v, want node restart", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("authorization failure caused effects: %#v", runtime.events)
	}

	request.RestartAuthorized = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop:machine-id", "update-resources:machine-id:2:2048", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want one recycle %#v", runtime.events, wantEvents)
	}
	if want := []MachineResources{{MachineType: "virt,virtualization=on", CPUs: 2, MemoryMiB: 2048}}; !reflect.DeepEqual(runtime.resources, want) {
		t.Fatalf("resource updates = %#v, want %#v", runtime.resources, want)
	}
}

func TestStackUpHugeTLBChangeRestartsWithoutRecreation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {HugetlbBacked: true, CPUs: 2, MemoryMiB: 2048}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.HugetlbBacked = true
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
		t.Fatalf("authorization error = %#v, want node restart", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("authorization failure caused effects: %#v", runtime.events)
	}

	request.RestartAuthorized = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop:machine-id", "update-resources:machine-id:2:2048", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want one recycle %#v", runtime.events, wantEvents)
	}
	if want := []MachineResources{{HugetlbBacked: true, CPUs: 2, MemoryMiB: 2048}}; !reflect.DeepEqual(runtime.resources, want) {
		t.Fatalf("resource updates = %#v, want %#v", runtime.resources, want)
	}
}

func TestStackUpMemoryMergeChangeRestartsWithoutRecreation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {MemoryMerge: new(false), CPUs: 2, MemoryMiB: 2048}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.MemoryMergeDisabled = true
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
		t.Fatalf("authorization error = %#v, want node restart", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("authorization failure caused effects: %#v", runtime.events)
	}

	request.RestartAuthorized = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop:machine-id", "update-resources:machine-id:2:2048", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want one recycle %#v", runtime.events, wantEvents)
	}
	if want := []MachineResources{{MemoryMergeDisabled: true, CPUs: 2, MemoryMiB: 2048}}; !reflect.DeepEqual(runtime.resources, want) {
		t.Fatalf("resource updates = %#v, want %#v", runtime.resources, want)
	}
}

// Adding a TPM to an existing stack VM keeps its disk and identity: stack up
// restarts the guest once with the TPM attached.
func TestStackUpTPMChangeRestartsWithoutRecreation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.CPUs = 2
	machine.MemoryMiB = 2048
	machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "boot"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{}
	service := NewStackService(store, runtime)
	config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {TPM: &TPMConfig{}, CPUs: 2, MemoryMiB: 2048}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	resolved.Spec.TPM = true
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"node"}) {
		t.Fatalf("authorization error = %#v, want node restart", err)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("authorization failure caused effects: %#v", runtime.events)
	}
	request.RestartAuthorized = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"stop:machine-id", "update-resources:machine-id:2:2048", "start:machine-id", "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, wantEvents) {
		t.Fatalf("events = %#v, want one recycle %#v", runtime.events, wantEvents)
	}
	if want := []MachineResources{{TPM: true, CPUs: 2, MemoryMiB: 2048}}; !reflect.DeepEqual(runtime.resources, want) {
		t.Fatalf("resource updates = %#v, want %#v", runtime.resources, want)
	}
}
