// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

var ErrAttachmentChanged = errors.New("machine network attachments changed during operation")

type attachmentService struct {
	Store           MachineStore
	Runtime         backend.NetworkAttacher
	Observer        backend.NetworkAttachmentObserver
	Cleaner         backend.NetworkAttachmentCleaner
	Networks        vmnetwork.NICManager
	NetworkObserver vmnetwork.NICObserver
	Links           backend.NetworkLinkSetter
}

func (s attachmentService) Reconcile(ctx context.Context, target string) (domain.Machine, error) {
	if s.Store == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine network reconciliation service is unavailable"}
	}
	machine, err := s.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	domain.NormalizeMachineNICs(&machine)
	if machine.State == domain.MachineStopped && machine.Runtime == nil {
		return machine, nil
	}
	if machine.State == domain.MachineFrozen {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "frozen machine network attachments cannot be reconciled",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}},
			Hint:   fmt.Sprintf("run 'vm unpause %s' first", machine.Name),
		}
	}
	if machine.State != domain.MachineRunning || machine.Runtime == nil {
		return domain.Machine{}, restartRequired(machine, "saved machine and runtime state disagree", nil, vmnetwork.NICRuntimeObservation{})
	}
	if machine.Runtime.BootID == "" {
		return domain.Machine{}, restartRequired(machine, "current runtime has no boot identity", nil, vmnetwork.NICRuntimeObservation{})
	}
	if !supportsLiveNetworkAttach(machine) || machine.Runtime.NetworkTopologyVersion != pciplan.NetworkTopologyVersion || machine.Runtime.Hardware == nil {
		return domain.Machine{}, restartRequired(machine, "current runtime does not support managed NIC reconciliation", nil, vmnetwork.NICRuntimeObservation{})
	}
	if s.Runtime == nil || s.Observer == nil || s.Cleaner == nil || s.Networks == nil || s.NetworkObserver == nil {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine network reconciliation is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   fmt.Sprintf("stop and start %s to reconcile its network attachments", machine.Name),
		}
	}

	desired := make(map[string]domain.MachineNIC, len(machine.NICs))
	for _, nic := range machine.NICs {
		desired[nic.AttachmentID] = nic
	}
	for index := 0; index < len(machine.Runtime.NICs); {
		runtimeNIC := machine.Runtime.NICs[index]
		wanted, referenced := desired[runtimeNIC.AttachmentID]
		if referenced && (runtimeNIC.NetworkID != wanted.NetworkID || runtimeNIC.Slot != wanted.Slot) {
			return domain.Machine{}, restartRequired(machine, "saved NIC identity does not match desired attachment", &runtimeNIC, vmnetwork.NICRuntimeObservation{})
		}
		if !referenced {
			machine, err = s.reconcileOrphan(ctx, machine, runtimeNIC)
			if err != nil {
				return domain.Machine{}, err
			}
			continue
		}
		machine, err = s.reconcileReferenced(ctx, machine, wanted, runtimeNIC)
		if err != nil {
			return domain.Machine{}, err
		}
		delete(desired, runtimeNIC.AttachmentID)
		index++
	}
	if len(desired) != 0 {
		names := make([]string, 0, len(desired))
		for _, nic := range desired {
			names = append(names, nic.NetworkName)
		}
		slices.Sort(names)
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "running machine is missing saved network runtime state",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "networks", Lines: names}},
			Hint:   fmt.Sprintf("stop and start %s to rebuild its network attachments", machine.Name), Cause: ErrAttachmentChanged,
		}
	}
	return machine, nil
}

func (s attachmentService) reconcileReferenced(ctx context.Context, machine domain.Machine, desired domain.MachineNIC, runtimeNIC domain.RuntimeNIC) (domain.Machine, error) {
	if desired.NativeDevice != "" {
		tap, err := s.NetworkObserver.ObserveNIC(ctx, runtimeNIC)
		if err != nil {
			return domain.Machine{}, err
		}
		if runtimeNIC.Phase != domain.RuntimeNICAttached || runtimeNIC.DeviceID != "" || runtimeNIC.NetdevID != "" || !tap.NamespaceAlive || !tap.NamespaceOwned || !tap.TapPresent {
			return domain.Machine{}, restartRequired(machine, "native device uplink requires a complete runtime attachment", &runtimeNIC, tap)
		}
		return machine, nil
	}
	qemuState, tapState, err := s.observeNIC(ctx, machine, runtimeNIC)
	if err != nil {
		return domain.Machine{}, err
	}
	consistent := qemuState.DevicePresent && qemuState.NetdevID == runtimeNIC.NetdevID &&
		tapState.NamespaceAlive && tapState.NamespaceOwned && tapState.TapPresent
	switch runtimeNIC.Phase {
	case domain.RuntimeNICAttached, domain.RuntimeNICLinkPending:
		if !consistent {
			return domain.Machine{}, restartRequired(machine, "attached NIC effects do not match saved state", &runtimeNIC, tapState, qemuState)
		}
		if runtimeNIC.Phase == domain.RuntimeNICLinkPending {
			return s.applyLink(ctx, machine, desired, runtimeNIC)
		}
		return machine, nil
	case domain.RuntimeNICPrepared:
		if qemuState.DevicePresent {
			if !consistent {
				return domain.Machine{}, restartRequired(machine, "prepared NIC has contradictory runtime effects", &runtimeNIC, tapState, qemuState)
			}
			runtimeNIC.Phase = domain.RuntimeNICAttached
			return s.saveRuntimeNIC(ctx, machine, machine.Runtime.NICs[runtimeNICIndex(machine, runtimeNIC.AttachmentID)], runtimeNIC, desired.NetworkName)
		}
	default:
		return domain.Machine{}, restartRequired(machine, "saved NIC phase is invalid", &runtimeNIC, tapState, qemuState)
	}

	if err := s.Cleaner.RemoveNetworkAttachmentBackend(ctx, machine, runtimeNIC); err != nil {
		return domain.Machine{}, err
	}
	prepared, err := s.Networks.PrepareNIC(ctx, machine, desired)
	if err != nil {
		return domain.Machine{}, err
	}
	refreshed := runtimeNIC
	refreshed.Tap = prepared.Tap
	refreshed.NamespacePID = prepared.NamespacePID
	refreshed.Phase = domain.RuntimeNICPrepared
	saved, err := s.saveRuntimeNIC(ctx, machine, runtimeNIC, refreshed, desired.NetworkName)
	if err != nil {
		return domain.Machine{}, closePreparedDescriptor(prepared, err)
	}
	attached, attachErr := s.Runtime.AttachNetwork(ctx, saved, desired, prepared)
	if attachErr != nil {
		qemuState, tapState, observeErr := s.observeNIC(context.WithoutCancel(ctx), saved, refreshed)
		if observeErr == nil && qemuState.DevicePresent && qemuState.NetdevID == refreshed.NetdevID && tapState.NamespaceAlive && tapState.NamespaceOwned && tapState.TapPresent {
			attached = refreshed
			attached.Phase = domain.RuntimeNICAttached
		} else {
			if observeErr != nil {
				attachErr = diagnostic.WithRelated(attachErr, observeErr)
			}
			return domain.Machine{}, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "prepared network attachment did not converge",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: desired.NetworkName}, {Label: "saved attachment phase", Value: string(domain.RuntimeNICPrepared)}},
				Hint:   fmt.Sprintf("retry 'vm network reconcile --machine %s'; stop and start the machine if the state remains ambiguous", machine.Name), Cause: attachErr,
			}
		}
	}
	if attached.AttachmentID != refreshed.AttachmentID || attached.NetworkID != refreshed.NetworkID || attached.Slot != refreshed.Slot ||
		attached.DeviceID != refreshed.DeviceID || attached.NetdevID != refreshed.NetdevID || attached.Tap != refreshed.Tap ||
		attached.NamespacePID != refreshed.NamespacePID || attached.Phase != domain.RuntimeNICAttached {
		return domain.Machine{}, restartRequired(saved, "network backend returned a contradictory attached identity", &refreshed, tapState)
	}
	return s.saveRuntimeNIC(ctx, saved, refreshed, attached, desired.NetworkName)
}

func (s attachmentService) reconcileOrphan(ctx context.Context, machine domain.Machine, runtimeNIC domain.RuntimeNIC) (domain.Machine, error) {
	if runtimeNIC.NetdevID == "" {
		return domain.Machine{}, restartRequired(machine, "native device uplink is no longer declared", &runtimeNIC, vmnetwork.NICRuntimeObservation{})
	}
	qemuState, tapState, err := s.observeNIC(ctx, machine, runtimeNIC)
	if err != nil {
		return domain.Machine{}, err
	}
	if runtimeNIC.Phase != domain.RuntimeNICPrepared || qemuState.DevicePresent {
		return domain.Machine{}, restartRequired(machine, "unreferenced NIC cannot be removed safely while the guest is running", &runtimeNIC, tapState, qemuState)
	}
	if err := s.Cleaner.RemoveNetworkAttachmentBackend(ctx, machine, runtimeNIC); err != nil {
		return domain.Machine{}, err
	}
	if err := s.Networks.ReleaseNIC(ctx, domain.NICAttachment{AttachmentID: runtimeNIC.AttachmentID, Slot: runtimeNIC.Slot, NetworkID: runtimeNIC.NetworkID, Tap: runtimeNIC.Tap, NamespacePID: runtimeNIC.NamespacePID}); err != nil {
		return domain.Machine{}, err
	}
	return s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		index := matchingRuntimeNIC(*current, machine.Runtime.BootID, runtimeNIC)
		if index < 0 {
			return attachmentRace(current, "remove unreferenced prepared attachment", runtimeNIC.NetworkID)
		}
		if err := changeRuntimeNICLayout(current, runtimeNIC.AttachmentID, ""); err != nil {
			return err
		}
		current.Runtime.NICs = append(current.Runtime.NICs[:index], current.Runtime.NICs[index+1:]...)
		return nil
	})
}

func (s attachmentService) observeNIC(ctx context.Context, machine domain.Machine, runtimeNIC domain.RuntimeNIC) (backend.NetworkAttachmentObservation, vmnetwork.NICRuntimeObservation, error) {
	qemuState, err := s.Observer.ObserveNetworkAttachment(ctx, machine, runtimeNIC)
	if err != nil {
		return backend.NetworkAttachmentObservation{}, vmnetwork.NICRuntimeObservation{}, err
	}
	tapState, err := s.NetworkObserver.ObserveNIC(ctx, runtimeNIC)
	if err != nil {
		return backend.NetworkAttachmentObservation{}, vmnetwork.NICRuntimeObservation{}, err
	}
	return qemuState, tapState, nil
}

func (s attachmentService) saveRuntimeNIC(ctx context.Context, machine domain.Machine, expected, desired domain.RuntimeNIC, networkName string) (domain.Machine, error) {
	return s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		index := matchingRuntimeNIC(*current, machine.Runtime.BootID, expected)
		if index < 0 {
			return attachmentRace(current, "reconcile", networkName)
		}
		current.Runtime.NICs[index] = desired
		return nil
	})
}

func matchingRuntimeNIC(machine domain.Machine, bootID string, expected domain.RuntimeNIC) int {
	if machine.Runtime == nil || machine.Runtime.BootID != bootID {
		return -1
	}
	for index, nic := range machine.Runtime.NICs {
		if nic.AttachmentID == expected.AttachmentID && nic == expected {
			return index
		}
	}
	return -1
}

func runtimeNICIndex(machine domain.Machine, attachmentID string) int {
	if machine.Runtime == nil {
		return -1
	}
	for index, nic := range machine.Runtime.NICs {
		if nic.AttachmentID == attachmentID {
			return index
		}
	}
	return -1
}

func closePreparedDescriptor(prepared domain.NICAttachment, primary error) error {
	if prepared.TapFile == nil {
		return primary
	}
	if err := prepared.TapFile.Close(); err != nil {
		return diagnostic.WithRelated(primary, fmt.Errorf("close TAP descriptor: %w", err))
	}
	return primary
}

func restartRequired(machine domain.Machine, reason string, nic *domain.RuntimeNIC, tap vmnetwork.NICRuntimeObservation, qemu ...backend.NetworkAttachmentObservation) error {
	fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "reason", Value: reason}}
	if nic != nil {
		fields = append(fields,
			diagnostic.Field{Label: "network ID", Value: nic.NetworkID},
			diagnostic.Field{Label: "saved attachment phase", Value: string(nic.Phase)},
			diagnostic.Field{Label: "device ID", Value: nic.DeviceID},
			diagnostic.Field{Label: "netdev ID", Value: nic.NetdevID},
		)
	}
	if len(qemu) != 0 {
		fields = append(fields,
			diagnostic.Field{Label: "QEMU device present", Value: fmt.Sprint(qemu[0].DevicePresent)},
			diagnostic.Field{Label: "observed QEMU netdev", Value: qemu[0].NetdevID},
			diagnostic.Field{Label: "TAP present", Value: fmt.Sprint(tap.TapPresent)},
			diagnostic.Field{Label: "network namespace owned", Value: fmt.Sprint(tap.NamespaceOwned)},
		)
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine network attachments require restart reconciliation",
		Fields: fields, Hint: fmt.Sprintf("stop and start %s to rebuild its network attachments", machine.Name), Cause: ErrAttachmentChanged,
	}
}

func (s attachmentService) Attach(ctx context.Context, target string, nic domain.MachineNIC) (domain.Machine, error) {
	return s.attach(ctx, target, "", nic, false)
}

func (s attachmentService) AttachStack(ctx context.Context, target, stack string, nic domain.MachineNIC) (domain.Machine, error) {
	return s.attach(ctx, target, stack, nic, true)
}

func (s attachmentService) attach(ctx context.Context, target, stack string, nic domain.MachineNIC, plannedSlot bool) (domain.Machine, error) {
	var machine domain.Machine
	var err error
	if stack == "" {
		machine, err = s.prepare(ctx, target)
	} else {
		machine, err = s.prepareStack(ctx, target, stack)
	}
	if err != nil {
		return domain.Machine{}, err
	}
	if nic.NativeDevice != "" && machine.State != domain.MachineStopped {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "native device uplinks cannot be attached live", Hint: "stop the machine before changing its device uplink"}
	}
	if plannedSlot && machine.State == domain.MachineFrozen {
		return domain.Machine{}, attachmentRace(&machine, "stack reconciliation", nic.NetworkName)
	}
	for index, existing := range machine.NICs {
		if existing.NetworkID == nic.NetworkID || existing.NetworkName == nic.NetworkName {
			runtimeIndex := runtimeNICIndex(machine, existing.AttachmentID)
			pending := runtimeIndex >= 0 && machine.Runtime.NICs[runtimeIndex].Phase == domain.RuntimeNICLinkPending
			if !plannedSlot && (existing.LinkDown || pending) {
				if (nic.MAC != "" && nic.MAC != existing.MAC) || (nic.IP != "" && nic.IP != existing.IP) {
					return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "reconnecting a network requires the existing NIC settings",
						Fields: []diagnostic.Field{
							{Label: "machine", Value: machine.Name}, {Label: "network", Value: existing.NetworkName},
							{Label: "saved MAC", Value: existing.MAC}, {Label: "requested MAC", Value: nic.MAC},
							{Label: "saved IP", Value: existing.IP}, {Label: "requested IP", Value: nic.IP},
						},
						Hint: "omit --mac and --ip to reconnect the existing NIC", Cause: ErrAttachmentChanged}
				}
				return s.changeLink(ctx, machine, index, false)
			}
			return domain.Machine{}, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "network is already attached to machine",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}},
				Hint:   "inspect the machine before retrying", Cause: ErrAttachmentChanged,
			}
		}
	}

	nic.AttachmentID = nic.NetworkID
	if nic.AttachmentID == "" {
		nic.AttachmentID = nic.NetworkName
	}
	availableSlot := availableNICSlot(machine.NICs)
	if plannedSlot && nic.Slot != availableSlot {
		return domain.Machine{}, attachmentRace(&machine, "attach", nic.NetworkName)
	}
	nic.Slot = availableSlot
	if machine.State == domain.MachineStopped {
		return s.saveStoppedAttach(ctx, machine, nic)
	}
	if !supportsLiveNetworkAttach(machine) {
		machineType := machine.MachineType
		if machineType == "" {
			machineType = "q35"
		}
		nicModel := machine.NICModel
		if nicModel == "" {
			nicModel = "virtio-net-pci"
		}
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine configuration does not support live network attachment",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "architecture", Value: machine.Arch}, {Label: "machine type", Value: machineType}, {Label: "NIC model", Value: nicModel}, {Label: "supported configuration", Value: "x86_64 Q35 with virtio-net-pci"}},
			Hint:   fmt.Sprintf("stop %s, attach the network while it is stopped, then start it", machine.Name),
		}
	}
	if machine.Runtime == nil || machine.Runtime.NetworkTopologyVersion != pciplan.NetworkTopologyVersion || machine.Runtime.Hardware == nil {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine runtime does not support live network attachment",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}},
			Hint:   fmt.Sprintf("stop and start %s once before retrying the attachment", machine.Name),
		}
	}
	if s.Runtime == nil || s.Networks == nil {
		return domain.Machine{}, unavailableAttachment(machine, nic.NetworkName)
	}
	prepared, err := s.Networks.PrepareNIC(ctx, machine, nic)
	if err != nil {
		return domain.Machine{}, err
	}
	preparedRuntime := domain.RuntimeNIC{
		AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID,
		Tap: prepared.Tap, NamespacePID: prepared.NamespacePID,
		DeviceID: fmt.Sprintf("nic-device-%d", nic.Slot), NetdevID: fmt.Sprintf("nic-netdev-%d", nic.Slot),
		Phase: domain.RuntimeNICPrepared,
	}
	saved, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		if !sameAttachmentSnapshot(*current, machine) {
			return attachmentRace(current, "attach", nic.NetworkName)
		}
		if err := changeRuntimeNICLayout(current, "", nic.AttachmentID); err != nil {
			return err
		}
		current.NICs = append(current.NICs, nic)
		current.Runtime.NICs = append(current.Runtime.NICs, preparedRuntime)
		return nil
	})
	if err != nil {
		cleanupErr := s.Networks.ReleaseNIC(context.WithoutCancel(ctx), prepared)
		if cleanupErr != nil {
			return domain.Machine{}, &diagnostic.Error{
				Code: diagnostic.CodeInternal, Summary: "network attachment could not be saved and cleanup was incomplete",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}},
				Hint:   "inspect the machine network namespace before retrying", Cause: err, Related: []error{cleanupErr},
			}
		}
		return domain.Machine{}, err
	}
	runtimeNIC, err := s.Runtime.AttachNetwork(ctx, saved, nic, prepared)
	if err != nil {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network attachment did not complete",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}, {Label: "saved attachment phase", Value: string(domain.RuntimeNICPrepared)}},
			Hint:   fmt.Sprintf("stop and start %s to reconcile the prepared attachment", machine.Name), Cause: err,
		}
	}
	attached, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		if current.Runtime == nil || current.Runtime.BootID != saved.Runtime.BootID {
			return attachmentRace(current, "finish attach", nic.NetworkName)
		}
		for index := range current.Runtime.NICs {
			if current.Runtime.NICs[index].AttachmentID == nic.AttachmentID {
				current.Runtime.NICs[index] = runtimeNIC
				return nil
			}
		}
		return attachmentRace(current, "finish attach", nic.NetworkName)
	})
	if err != nil {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "network was attached but its completed state could not be saved",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}, {Label: "saved attachment phase", Value: string(domain.RuntimeNICPrepared)}, {Label: "observed runtime state", Value: "attached"}},
			Hint:   fmt.Sprintf("stop and start %s before retrying", machine.Name), Cause: err,
		}
	}
	return attached, nil
}

// Only callers that have established absence of the old frontend may release
// its position. Prepared attachments retain their reservation until that point.
func changeRuntimeNICLayout(machine *domain.Machine, removed, added string) error {
	if machine.Runtime == nil || machine.Runtime.Hardware == nil {
		return nil
	}
	var inventory []pciplan.Device
	for _, device := range machine.Runtime.Hardware.Devices {
		if removed != "" && device.ID == "nic:"+removed {
			continue
		}
		inventory = append(inventory, pciplan.Device{ID: device.ID, VFs: device.VFCount})
	}
	if added != "" {
		inventory = append(inventory, pciplan.Device{ID: "nic:" + added})
	}
	layout, err := pciplan.Plan(machine.Name, inventory, machine.Runtime.Hardware)
	if err != nil {
		return err
	}
	if added != "" {
		assigned, err := layout.Lookup("nic:" + added)
		if err != nil {
			return err
		}
		for _, bus := range machine.Runtime.Hardware.Buses {
			if bus.Number == assigned.Address.Bus && bus.Dormant {
				return restartRequired(*machine, "new NIC requires an additional PCI root port", nil, vmnetwork.NICRuntimeObservation{})
			}
		}
	}
	// Live changes can use existing ports, but only a new launch can grow the
	// materialized topology and replenish its spare ports.
	layout.Buses = slices.Clone(machine.Runtime.Hardware.Buses)
	machine.Runtime.Hardware, machine.Hardware = layout, layout
	return nil
}

func (s attachmentService) UpdateStack(ctx context.Context, target, stack string, expected, desired []domain.MachineNIC) (domain.Machine, error) {
	machine, err := s.prepareStack(ctx, target, stack)
	if err != nil {
		return domain.Machine{}, err
	}
	if machine.State != domain.MachineStopped {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "stack machine networks can only be replaced while the guest is stopped",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}},
			Hint:   "retry 'vm stack up' so it can reconcile the complete network change",
		}
	}
	if machine.Runtime != nil || !slices.Equal(machine.NICs, expected) {
		return domain.Machine{}, attachmentRace(&machine, "stack reconciliation", stack)
	}
	if err := validatePlannedStackNICs(machine, desired); err != nil {
		return domain.Machine{}, err
	}
	return s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		domain.NormalizeMachineNICs(current)
		if current.Stack != stack || current.State != domain.MachineStopped || current.Runtime != nil ||
			!slices.Equal(current.NICs, expected) {
			return attachmentRace(current, "stack reconciliation", stack)
		}
		current.NICs = append([]domain.MachineNIC(nil), desired...)
		return nil
	})
}

func validatePlannedStackNICs(machine domain.Machine, desired []domain.MachineNIC) error {

	attachments := make(map[string]struct{}, len(desired))
	networks := make(map[string]struct{}, len(desired))
	slots := make(map[int]struct{}, len(desired))
	macs := make(map[string]struct{}, len(desired))
	for _, nic := range desired {
		if nic.AttachmentID == "" || nic.NetworkID == "" || nic.NetworkName == "" || nic.Slot < 0 {
			return invalidPlannedStackNIC(machine, nic, "required identity or slot is invalid")
		}
		if _, exists := attachments[nic.AttachmentID]; exists {
			return invalidPlannedStackNIC(machine, nic, "attachment identity is duplicated")
		}
		if _, exists := networks[nic.NetworkID]; exists {
			return invalidPlannedStackNIC(machine, nic, "network is duplicated")
		}
		if _, exists := slots[nic.Slot]; exists {
			return invalidPlannedStackNIC(machine, nic, "slot is duplicated")
		}
		if nic.MAC != "" {
			if _, exists := macs[nic.MAC]; exists {
				return invalidPlannedStackNIC(machine, nic, "MAC address is duplicated")
			}
			macs[nic.MAC] = struct{}{}
		}
		attachments[nic.AttachmentID] = struct{}{}
		networks[nic.NetworkID] = struct{}{}
		slots[nic.Slot] = struct{}{}
	}
	return nil
}

func invalidPlannedStackNIC(machine domain.Machine, nic domain.MachineNIC, problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "planned stack network change is invalid",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}, {Label: "problem", Value: problem}},
	}
}

func (s attachmentService) Detach(ctx context.Context, target, networkID string) (domain.Machine, error) {
	machine, err := s.prepare(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	for i, nic := range machine.NICs {
		if nic.NetworkID == networkID {
			return s.changeLink(ctx, machine, i, true)
		}
	}
	if machine.Runtime != nil {
		for _, nic := range machine.Runtime.NICs {
			if nic.NetworkID == networkID {
				return domain.Machine{}, restartRequired(machine, "runtime NIC has no matching saved attachment", &nic, vmnetwork.NICRuntimeObservation{})
			}
		}
	}
	return machine, nil
}

// Save the requested carrier state before changing the running guest. The pending
// phase makes an interrupted QMP call safe to repeat, even if it took effect.
func (s attachmentService) changeLink(ctx context.Context, machine domain.Machine, index int, down bool) (domain.Machine, error) {
	nic := machine.NICs[index]
	if nic.NativeDevice != "" {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "native device uplink has no guest NIC link", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}, {Label: "device", Value: nic.NativeDevice}}}
	}
	live := machine.State == domain.MachineRunning
	runtimeIndex := runtimeNICIndex(machine, nic.AttachmentID)
	pending := false
	if !live && machine.Runtime != nil {
		return domain.Machine{}, restartRequired(machine, "stopped machine still has a runtime", nil, vmnetwork.NICRuntimeObservation{})
	}
	if live {
		if runtimeIndex < 0 {
			return domain.Machine{}, restartRequired(machine, "managed NIC has no runtime identity", nil, vmnetwork.NICRuntimeObservation{})
		}
		runtimeNIC := machine.Runtime.NICs[runtimeIndex]
		pending = runtimeNIC.Phase == domain.RuntimeNICLinkPending
		if runtimeNIC.DeviceID == "" || runtimeNIC.NetworkID != nic.NetworkID || runtimeNIC.Slot != nic.Slot || (!pending && runtimeNIC.Phase != domain.RuntimeNICAttached) {
			return domain.Machine{}, restartRequired(machine, "managed NIC has no confirmed runtime attachment", &runtimeNIC, vmnetwork.NICRuntimeObservation{})
		}
		if s.Links == nil {
			return domain.Machine{}, unavailableAttachment(machine, nic.NetworkName)
		}
	}
	if nic.LinkDown == down && !pending {
		return machine, nil
	}
	saved, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		if !sameAttachmentSnapshot(*current, machine) {
			return attachmentRace(current, "change link", nic.NetworkName)
		}
		current.NICs[index].LinkDown = down
		if live {
			current.Runtime.NICs[runtimeIndex].Phase = domain.RuntimeNICLinkPending
		}
		return nil
	})
	if err != nil || !live {
		return saved, err
	}
	return s.applyLink(ctx, saved, saved.NICs[index], saved.Runtime.NICs[runtimeIndex])
}

func (s attachmentService) applyLink(ctx context.Context, machine domain.Machine, desired domain.MachineNIC, runtimeNIC domain.RuntimeNIC) (domain.Machine, error) {
	if s.Links == nil {
		return domain.Machine{}, unavailableAttachment(machine, desired.NetworkName)
	}
	if err := s.Links.SetNetworkLink(ctx, machine, runtimeNIC, !desired.LinkDown); err != nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine network link change is pending",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: desired.NetworkName}},
			Hint:   "retry the network command to apply the saved link state", Cause: err}
	}
	applied := runtimeNIC
	applied.Phase = domain.RuntimeNICAttached
	return s.saveRuntimeNIC(ctx, machine, runtimeNIC, applied, desired.NetworkName)
}

func (s attachmentService) prepare(ctx context.Context, target string) (domain.Machine, error) {
	if s.Store == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine network attachment service is unavailable"}
	}
	machine, err := s.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	domain.NormalizeMachineNICs(&machine)
	if machine.Stack != "" {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "stack-managed machine network attachments cannot be changed directly",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "stack", Value: machine.Stack}},
			Hint:   "edit the stack configuration and redeploy it",
		}
	}
	if machine.State == domain.MachineFrozen {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "frozen machine network attachments cannot be changed",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}},
			Hint:   fmt.Sprintf("run 'vm unpause %s' first", machine.Name),
		}
	}
	if machine.State != domain.MachineStopped && machine.State != domain.MachineRunning {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "machine has an invalid saved state", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}}}
	}
	return machine, nil
}

func (s attachmentService) prepareStack(ctx context.Context, target, stack string) (domain.Machine, error) {
	if s.Store == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine network attachment service is unavailable"}
	}
	machine, err := s.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	domain.NormalizeMachineNICs(&machine)
	if stack == "" || machine.Stack != stack {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "stack machine ownership changed during network reconciliation",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected stack", Value: stack}, {Label: "saved stack", Value: machine.Stack}},
			Hint:   "inspect the stack and retry 'vm stack up'", Cause: ErrAttachmentChanged,
		}
	}
	if machine.State != domain.MachineStopped && machine.State != domain.MachineRunning && machine.State != domain.MachineFrozen {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "machine has an invalid saved state", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}}}
	}
	return machine, nil
}

func (s attachmentService) saveStoppedAttach(ctx context.Context, machine domain.Machine, nic domain.MachineNIC) (domain.Machine, error) {
	return s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		if !sameAttachmentSnapshot(*current, machine) {
			return attachmentRace(current, "attach", nic.NetworkName)
		}
		current.NICs = append(current.NICs, nic)
		return nil
	})
}

func sameAttachmentSnapshot(current, snapshot domain.Machine) bool {
	return current.State == snapshot.State && current.Stack == snapshot.Stack &&
		slices.Equal(current.NICs, snapshot.NICs) && reflect.DeepEqual(current.Runtime, snapshot.Runtime)
}

func availableNICSlot(nics []domain.MachineNIC) int {
	used := make(map[int]struct{}, len(nics))
	for _, nic := range nics {
		used[nic.Slot] = struct{}{}
	}
	start := 0
	for slot := start; ; slot++ {
		if _, exists := used[slot]; !exists {
			return slot
		}
	}
}

func attachmentRace(machine *domain.Machine, operation, network string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine network attachments changed during " + operation,
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: network}},
		Hint:   "inspect the machine and retry", Cause: ErrAttachmentChanged,
	}
}

func unavailableAttachment(machine domain.Machine, network string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "live network attachment is unavailable",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: network}},
		Hint:   "restart the machine with a QEMU backend that supports live network attachment",
	}
}

func supportsLiveNetworkAttach(machine domain.Machine) bool {
	if machine.Arch != "" && machine.Arch != "x86_64" && machine.Arch != "amd64" {
		return false
	}
	if !domain.IsQ35(machine.MachineType) {
		return false
	}
	return machine.NICModel == "" || machine.NICModel == "virtio-net-pci"
}
