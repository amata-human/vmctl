// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestLiveNICUsesOnlyMaterializedPorts(t *testing.T) {
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "disk"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{Name: "node", Hardware: layout, Runtime: &domain.Runtime{Hardware: layout}}
	for i := 0; i < 8; i++ {
		if err := changeRuntimeNICLayout(&machine, "", fmt.Sprintf("net-%d", i)); err != nil {
			t.Fatal(err)
		}
		if got := pciplan.LiveCapacity(machine.Runtime.Hardware); got != 7-i {
			t.Fatalf("live capacity=%d, want %d", got, 7-i)
		}
	}
	err = changeRuntimeNICLayout(&machine, "", "overflow")
	want := "machine network attachments require restart reconciliation\n  machine: node\n  reason: new NIC requires an additional PCI root port\n  hint: stop and start node to rebuild its network attachments"
	if err == nil || err.Error() != want || !errors.Is(err, ErrAttachmentChanged) {
		t.Fatalf("error=%v, want %s", err, want)
	}
	if len(machine.Runtime.Hardware.Devices) != 9 {
		t.Fatal("rejected attachment changed saved hardware")
	}
	if err := changeRuntimeNICLayout(&machine, "net-0", ""); err != nil {
		t.Fatal(err)
	}
	if err := changeRuntimeNICLayout(&machine, "", "replacement"); err != nil {
		t.Fatal(err)
	}
	assigned, err := machine.Runtime.Hardware.Lookup("nic:replacement")
	if err != nil {
		t.Fatal(err)
	}
	if assigned.Address.String() != "0000:02:00.0" {
		t.Fatalf("replacement address=%s", assigned.Address)
	}
}

type attachmentNetwork struct {
	events      *[]string
	observation vmnetwork.NICRuntimeObservation
	observeErr  error
	releaseErr  error
	prepareNIC  func(context.Context, domain.Machine, domain.MachineNIC) (domain.NICAttachment, error)
}

func (n attachmentNetwork) Prepare(_ context.Context, machine domain.Machine) (domain.NetworkAttachment, error) {
	*n.events = append(*n.events, "prepare-all-networks")
	result := domain.NetworkAttachment{}
	for _, nic := range machine.NICs {
		result.NICs = append(result.NICs, domain.NICAttachment{
			AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID, Tap: "tap-" + nic.NetworkName,
		})
	}
	return result, nil
}

func (n attachmentNetwork) Release(_ context.Context, _ domain.NetworkAttachment) error {
	*n.events = append(*n.events, "release-all-networks")
	return nil
}

func (attachmentNetwork) Destroy(context.Context, domain.Network) error { return nil }

func (n attachmentNetwork) PrepareNIC(ctx context.Context, machine domain.Machine, nic domain.MachineNIC) (domain.NICAttachment, error) {
	if n.prepareNIC != nil {
		return n.prepareNIC(ctx, machine, nic)
	}
	*n.events = append(*n.events, "prepare-network")
	return domain.NICAttachment{
		AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID,
		Tap: "tap-" + nic.NetworkName, NamespacePID: 4242,
	}, nil
}

func (n attachmentNetwork) ReleaseNIC(_ context.Context, _ domain.NICAttachment) error {
	*n.events = append(*n.events, "release-network")
	return n.releaseErr
}

func (n attachmentNetwork) ObserveNIC(_ context.Context, _ domain.RuntimeNIC) (vmnetwork.NICRuntimeObservation, error) {
	*n.events = append(*n.events, "observe-network")
	return n.observation, n.observeErr
}

func TestStoppedNetworkAttachmentUsesStableLowestAvailableSlot(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineStopped, NICs: []domain.MachineNIC{
			{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"},
			{AttachmentID: "storage-id", Slot: 2, NetworkID: "storage-id", NetworkName: "storage", MAC: "02:00:00:00:00:03"},
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, attachmentNetwork{events: new([]string)})
	updated, err := service.AttachNetwork(t.Context(), machine.ID, domain.MachineNIC{
		NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := updated.NICs[2]; got.AttachmentID != "data-id" || got.Slot != 1 {
		t.Fatalf("attached NIC = %#v, want stable identity data-id in slot 1", got)
	}
	updated, err = service.DetachNetwork(t.Context(), machine.ID, "data-id")
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.NICs) != 3 || !updated.NICs[2].LinkDown || updated.NICs[2].Slot != 1 || updated.State != domain.MachineStopped {
		t.Fatalf("stopped detach = %#v", updated)
	}
}

func TestRunningAttachPersistsAttachedRuntimePhase(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{
			QMPPath: "/qmp", BootID: "boot", NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: attachmentTestHardware(t)},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	var networkEvents []string
	backend := &fakeBackend{}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: &networkEvents})
	updated, err := service.AttachNetwork(t.Context(), machine.ID, domain.MachineNIC{
		NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02", IP: "10.80.0.12/24",
	})
	if err != nil {
		t.Fatal(err)
	}
	if join(backend.commands) != "attach-network" || len(networkEvents) != 1 || networkEvents[0] != "prepare-network" {
		t.Fatalf("backend/network events = %q/%#v", join(backend.commands), networkEvents)
	}
	if len(updated.NICs) != 1 || len(updated.Runtime.NICs) != 1 || updated.Runtime.NICs[0].Phase != domain.RuntimeNICAttached {
		t.Fatalf("attached machine = %#v", updated)
	}
}

type linkTestBackend struct {
	*fakeBackend
	linkErr error
}

func (b *linkTestBackend) SetNetworkLink(_ context.Context, _ domain.Machine, nic domain.RuntimeNIC, up bool) error {
	b.commands = append(b.commands, fmt.Sprintf("link %s %t", nic.DeviceID, up))
	return b.linkErr
}

func TestNetworkDisconnectAndReconnectPreserveRunningGuest(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	machine.Runtime.NICs[0].Phase = domain.RuntimeNICAttached
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	original, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &linkTestBackend{fakeBackend: &fakeBackend{}}
	service := NewMachineService(store, nil, runtime, attachmentNetwork{events: new([]string)})
	for range 2 {
		disconnected, err := service.DetachNetwork(t.Context(), machine.ID, "data-id")
		if err != nil {
			t.Fatal(err)
		}
		if len(disconnected.NICs) != 1 || !disconnected.NICs[0].LinkDown || disconnected.State != domain.MachineRunning || !reflect.DeepEqual(disconnected.Runtime, original.Runtime) {
			t.Fatalf("disconnected machine = %#v, expected just a link change", disconnected)
		}
	}
	conflicting := machine.NICs[0]
	conflicting.MAC = "02:00:00:00:00:07"
	_, err = service.AttachNetwork(t.Context(), machine.ID, conflicting)
	const wantConflict = "reconnecting a network requires the existing NIC settings\n  machine: node\n  network: data\n  saved MAC: 02:00:00:00:00:02\n  requested MAC: 02:00:00:00:00:07\n  hint: omit --mac and --ip to reconnect the existing NIC"
	if err == nil || err.Error() != wantConflict {
		t.Fatalf("reconnect with a different MAC = %v, want %q", err, wantConflict)
	}
	reconnected, err := service.AttachNetwork(t.Context(), machine.ID, machine.NICs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reconnected.NICs, original.NICs) || !reflect.DeepEqual(reconnected.Runtime, original.Runtime) || reconnected.State != domain.MachineRunning {
		t.Fatalf("reconnected machine = %#v, want original NIC and runtime", reconnected)
	}
	if got := join(runtime.commands); got != "link nic-device-1 false,link nic-device-1 true" {
		t.Fatalf("unexpected runtime effects %q", got)
	}
}

func TestStackManagedMachineRejectsImperativeAttachment(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, attachmentNetwork{events: new([]string)})
	_, err := service.AttachNetwork(t.Context(), "node", domain.MachineNIC{NetworkID: "data-id", NetworkName: "data"})
	want := "stack-managed machine network attachments cannot be changed directly\n" +
		"  machine: node\n" +
		"  stack: demo\n" +
		"  hint: edit the stack configuration and redeploy it"
	if err == nil || err.Error() != want {
		t.Fatalf("AttachNetwork error = %q, want %q", err, want)
	}
}

func TestStackNetworkEffectsRequireExactOwnerAndStoppedSnapshot(t *testing.T) {
	store := state.MustNew(t.TempDir())
	admin := domain.MachineNIC{AttachmentID: "admin-id", Slot: 0, NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:01"}
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped, NICs: []domain.MachineNIC{admin},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, attachmentNetwork{events: new([]string)})
	desired := []domain.MachineNIC{
		admin,
		{AttachmentID: "data-id", Slot: 1, NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02"},
	}
	if _, err := service.UpdateStackNetworks(t.Context(), machine.ID, "other", machine.NICs, desired); err == nil || !strings.Contains(err.Error(), "ownership changed") {
		t.Fatalf("wrong-owner update error = %v", err)
	}
	updated, err := service.UpdateStackNetworks(t.Context(), machine.ID, "demo", machine.NICs, desired)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.NICs) != 2 || updated.NICs[0] != admin || updated.NICs[1] != desired[1] {
		t.Fatalf("updated stack NICs = %#v", updated.NICs)
	}
	if _, err := service.UpdateStackNetworks(t.Context(), machine.ID, "demo", machine.NICs, desired); err == nil || !strings.Contains(err.Error(), "changed during stack reconciliation") {
		t.Fatalf("stale-snapshot update error = %v", err)
	}
}

func TestFailedLiveAttachRetainsPreparedStateForRestartReconciliation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Arch: "x86_64", State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/qmp", BootID: "boot", NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: attachmentTestHardware(t)},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("QMP disconnected")
	backend := &fakeBackend{attachErr: cause}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: new([]string)})
	_, err := service.AttachNetwork(t.Context(), machine.ID, domain.MachineNIC{NetworkID: "data-id", NetworkName: "data"})
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "saved attachment phase: prepared") || !strings.Contains(err.Error(), "stop and start node") {
		t.Fatalf("AttachNetwork error = %v", err)
	}
	saved, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if len(saved.NICs) != 1 || len(saved.Runtime.NICs) != 1 || saved.Runtime.NICs[0].Phase != domain.RuntimeNICPrepared {
		t.Fatalf("saved machine after interrupted attach = %#v", saved)
	}
}

func TestPreparedNetworkReconciliationFinalizesObservedAttachment(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	var networkEvents []string
	backend := &fakeBackend{observations: []backend.NetworkAttachmentObservation{{DevicePresent: true, NetdevID: "nic-netdev-1"}}}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: &networkEvents, observation: presentTapObservation()})
	updated, err := service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Runtime.NICs[0].Phase != domain.RuntimeNICAttached || join(backend.commands) != "observe-network" || join(networkEvents) != "observe-network" {
		t.Fatalf("reconciled machine/events = %#v, %q, %q", updated, join(backend.commands), join(networkEvents))
	}
}

func TestPreparedNetworkReconciliationCleansAndRetriesMissingDevice(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	var networkEvents []string
	backend := &fakeBackend{observations: []backend.NetworkAttachmentObservation{{}}}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: &networkEvents, observation: presentTapObservation()})
	updated, err := service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Runtime.NICs[0].Phase != domain.RuntimeNICAttached {
		t.Fatalf("reconciled runtime = %#v", updated.Runtime)
	}
	if got := join(backend.commands); got != "observe-network,cleanup-network-backend,attach-network" {
		t.Fatalf("backend commands = %q", got)
	}
	if got := join(networkEvents); got != "observe-network,prepare-network" {
		t.Fatalf("network events = %q", got)
	}
}

func TestPreparedNetworkReconciliationResolvesAmbiguousAttachByObservation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	disconnect := errors.New("QMP disconnected after device_add")
	backend := &fakeBackend{
		attachErr: disconnect,
		observations: []backend.NetworkAttachmentObservation{
			{}, {DevicePresent: true, NetdevID: "nic-netdev-1"},
		},
	}
	var networkEvents []string
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: &networkEvents, observation: presentTapObservation()})
	updated, err := service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Runtime.NICs[0].Phase != domain.RuntimeNICAttached {
		t.Fatalf("reconciled machine = %#v", updated)
	}
	if got := join(backend.commands); got != "observe-network,cleanup-network-backend,attach-network,observe-network" {
		t.Fatalf("backend commands = %q", got)
	}
}

func TestPreparedNetworkReconciliationRejectsDeviceWithoutTapExactly(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{observations: []backend.NetworkAttachmentObservation{{DevicePresent: true, NetdevID: "nic-netdev-1"}}}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: new([]string), observation: vmnetwork.NICRuntimeObservation{NamespaceAlive: true, NamespaceOwned: true}})
	_, err := service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	want := "machine network attachments require restart reconciliation\n" +
		"  machine: node\n" +
		"  reason: prepared NIC has contradictory runtime effects\n" +
		"  network ID: data-id\n" +
		"  saved attachment phase: prepared\n" +
		"  device ID: nic-device-1\n" +
		"  netdev ID: nic-netdev-1\n" +
		"  QEMU device present: true\n" +
		"  observed QEMU netdev: nic-netdev-1\n" +
		"  TAP present: false\n" +
		"  network namespace owned: true\n" +
		"  hint: stop and start node to rebuild its network attachments"
	if err == nil || err.Error() != want {
		t.Fatalf("ReconcileNetworkAttachments error = %q, want %q", err, want)
	}
}

func TestPreparedOrphanReconciliationRemovesUnreferencedEffects(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	layout, planErr := pciplan.Plan(machine.Name, []pciplan.Device{{ID: "nic:data-id"}, {ID: "root-disk"}}, nil)
	if planErr != nil {
		t.Fatal(planErr)
	}
	machine.Hardware = layout
	machine.Runtime.Hardware = layout
	machine.NICs = nil
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	var networkEvents []string
	backend := &fakeBackend{observations: []backend.NetworkAttachmentObservation{{}}}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: &networkEvents, observation: presentTapObservation()})
	updated, err := service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Runtime.NICs) != 0 || join(backend.commands) != "observe-network,cleanup-network-backend" || join(networkEvents) != "observe-network,release-network" {
		t.Fatalf("orphan result/events = %#v, %q, %q", updated, join(backend.commands), join(networkEvents))
	}
	freed, err := layout.Lookup("nic:data-id")
	if err != nil {
		t.Fatal(err)
	}
	next, err := pciplan.Plan(machine.Name, []pciplan.Device{{ID: "root-disk"}, {ID: "nic:new"}}, updated.Hardware)
	if err != nil {
		t.Fatal(err)
	}
	added, err := next.Lookup("nic:new")
	if err != nil {
		t.Fatal(err)
	}
	if added.Address != freed.Address || len(updated.Hardware.Devices) != 1 {
		t.Fatal("orphan cleanup did not release its PCI position")
	}

}

func TestPreparedNetworkReconciliationRejectsReplacedBootBeforeAttach(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	tap, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	var networkEvents []string
	networks := attachmentNetwork{
		events: &networkEvents, observation: presentTapObservation(),
		prepareNIC: func(ctx context.Context, _ domain.Machine, nic domain.MachineNIC) (domain.NICAttachment, error) {
			networkEvents = append(networkEvents, "prepare-network")
			if _, err := store.Update(ctx, machine.ID, func(current *domain.Machine) error {
				current.Runtime.BootID = "replacement-boot"
				return nil
			}); err != nil {
				return domain.NICAttachment{}, err
			}
			return domain.NICAttachment{AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID, Tap: "tap-data", NamespacePID: 4242, TapFile: tap}, nil
		},
	}
	backend := &fakeBackend{observations: []backend.NetworkAttachmentObservation{{}}}
	service := NewMachineService(store, nil, backend, networks)
	_, err = service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err == nil || !errors.Is(err, ErrAttachmentChanged) || !strings.Contains(err.Error(), "changed during reconcile") {
		t.Fatalf("ReconcileNetworkAttachments error = %v", err)
	}
	if got := join(backend.commands); got != "observe-network,cleanup-network-backend" {
		t.Fatalf("backend commands = %q", got)
	}
	if _, statErr := tap.Stat(); !errors.Is(statErr, os.ErrClosed) {
		t.Fatalf("prepared TAP descriptor state = %v, want closed", statErr)
	}
}

func TestAttachedNetworkReconciliationRequiresRestartWhenDeviceIsMissing(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	machine.Runtime.NICs[0].Phase = domain.RuntimeNICAttached
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{observations: []backend.NetworkAttachmentObservation{{}}}
	service := NewMachineService(store, nil, backend, attachmentNetwork{events: new([]string), observation: presentTapObservation()})
	_, err := service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err == nil || !strings.Contains(err.Error(), "attached NIC effects do not match saved state") || !strings.Contains(err.Error(), "stop and start node") {
		t.Fatalf("ReconcileNetworkAttachments error = %v", err)
	}
	if got := join(backend.commands); got != "observe-network" {
		t.Fatalf("backend commands = %q", got)
	}
}

func preparedAttachmentMachine(t *testing.T) domain.Machine {
	return domain.Machine{
		ID: "machine-id", Name: "node", Arch: "x86_64", State: domain.MachineRunning, NICs: []domain.MachineNIC{{AttachmentID: "data-id", Slot: 1, NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02"}},
		Runtime: &domain.Runtime{
			QMPPath: "/qmp", BootID: "boot", NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: attachmentTestHardware(t, "data-id"), NICs: []domain.RuntimeNIC{{AttachmentID: "data-id", Slot: 1, NetworkID: "data-id", Tap: "tap-data", NamespacePID: 4242, DeviceID: "nic-device-1", NetdevID: "nic-netdev-1", Phase: domain.RuntimeNICPrepared}},
		},
	}
}

func presentTapObservation() vmnetwork.NICRuntimeObservation {
	return vmnetwork.NICRuntimeObservation{NamespaceAlive: true, NamespaceOwned: true, TapPresent: true}
}

func TestNetworkLinkFailureIsRetryableWithoutRestart(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := preparedAttachmentMachine(t)
	machine.Runtime.NICs[0].Phase = domain.RuntimeNICAttached
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("link failed")
	runtime := &linkTestBackend{fakeBackend: &fakeBackend{}, linkErr: cause}
	service := NewMachineService(store, nil, runtime, attachmentNetwork{events: new([]string), observation: presentTapObservation()})
	_, err := service.DetachNetwork(t.Context(), machine.ID, "data-id")
	const want = "machine network link change is pending\n  machine: node\n  network: data\n  hint: retry the network command to apply the saved link state"
	if !errors.Is(err, cause) || err.Error() != want {
		t.Fatalf("DetachNetwork error = %v", err)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.NICs[0].LinkDown || saved.Runtime.NICs[0].Phase != domain.RuntimeNICLinkPending || saved.State != domain.MachineRunning {
		t.Fatalf("state after an ambiguous QMP reply = %#v", saved)
	}
	runtime.linkErr = nil
	saved, err = service.ReconcileNetworkAttachments(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.NICs[0].LinkDown || saved.Runtime.NICs[0].Phase != domain.RuntimeNICAttached || saved.Runtime.BootID != "boot" {
		t.Fatalf("reconciled machine = %#v", saved)
	}
	if got := join(runtime.commands); got != "link nic-device-1 false,observe-network,link nic-device-1 false" {
		t.Fatalf("unexpected runtime effects %q", got)
	}
}

func TestNativeAndManagedAttachmentsShareStableLogicalSlots(t *testing.T) {
	nic := domain.MachineNIC{AttachmentID: "uplink", NetworkID: "uplink", NetworkName: "fabric", NativeDevice: "mlx5", Slot: 40}
	if err := validatePlannedStackNICs(domain.Machine{Name: "dpu"}, []domain.MachineNIC{nic}); err != nil {
		t.Fatal(err)
	}
	if got := availableNICSlot([]domain.MachineNIC{nic}); got != 0 {
		t.Fatalf("slot=%d", got)
	}
}

func TestLegacyLiveAttachRejectedBeforePreparingNetwork(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			machine := domain.Machine{ID: "machine-id", Name: "node", Arch: "x86_64", State: domain.MachineRunning, Runtime: &domain.Runtime{BootID: "boot", NetworkTopologyVersion: version}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			before, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			var events []string
			backend := &fakeBackend{}
			service := NewMachineService(store, nil, backend, attachmentNetwork{events: &events})
			_, err = service.AttachNetwork(t.Context(), machine.ID, domain.MachineNIC{NetworkID: "data", NetworkName: "data"})
			want := "machine runtime does not support live network attachment\n  machine: node\n  network: data\n  hint: stop and start node once before retrying the attachment"
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
			if len(events) != 0 || len(backend.commands) != 0 {
				t.Fatalf("rejected attach caused effects: %v / %v", events, backend.commands)
			}
			after, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("rejected attach changed saved machine")
			}
		})
	}
}

func attachmentTestHardware(t *testing.T, ids ...string) *pciplan.Layout {
	t.Helper()
	var inventory []pciplan.Device
	for _, id := range ids {
		inventory = append(inventory, pciplan.Device{ID: "nic:" + id})
	}
	layout, err := pciplan.Plan("node", inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}
