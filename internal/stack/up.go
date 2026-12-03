// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// Up validates the resolved stack inputs, creates missing networks and
// machines in dependency order, starts stopped machines, and performs any
// requested readiness waits.
func (s StackService) Up(ctx context.Context, config Config, targets UpTargets, request UpRequest) (_ Result, returnErr error) {
	if err := config.RequireRuntimeSupport("up"); err != nil {
		return Result{}, err
	}
	if err := request.Config.RequireRuntimeSupport("up"); err != nil {
		return Result{}, err
	}
	if s.Store == nil {
		return Result{}, invalidStackOperation("stack store is unavailable")
	}
	release, err := s.Store.ClaimStackOperation(ctx, config.Name)
	if err != nil {
		return Result{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if err := s.Store.CheckStackActive(ctx, config.Name); err != nil {
		return Result{}, err
	}
	if !targets.valid || targets.stackName != config.Name || request.Config.Name != config.Name {
		return Result{}, invalidStackOperation("resolved stack targets do not match the request")
	}

	order, err := config.VMOrder()
	if err != nil {
		return Result{}, err
	}
	if len(request.Machines) != len(order) {
		return Result{}, invalidStackOperation("resolved machine inputs are incomplete")
	}

	declaredNetworks := make(map[string]struct{}, len(config.Networks))
	networks := make([]domain.Network, 0, len(targets.networks))
	for _, localName := range SortedKeys(config.Networks) {
		name := NetworkName(localName, config.Networks[localName])
		declaredNetworks[name] = struct{}{}
		network, ok := targets.networks[name]
		if !ok {
			return Result{}, invalidStackOperation("resolved network targets are incomplete")
		}
		networks = append(networks, network)
	}
	for _, name := range SortedKeys(targets.networks) {
		if _, declared := declaredNetworks[name]; declared || !targets.networkNew[name] {
			continue
		}
		networks = append(networks, targets.networks[name])
	}

	// ResolveUp happens before image resolution in the CLI. Recheck those
	// targets here so a concurrent resource cannot be adopted or overwritten.
	for _, localName := range SortedKeys(targets.volumes) {
		expected := targets.volumes[localName]
		current, err := s.Store.ResolveVolume(ctx, expected.Name)
		if targets.volumeNew[localName] {
			if errors.Is(err, identifier.ErrNotFound) {
				continue
			}
			if err != nil {
				return Result{}, err
			}
			return Result{}, staleStack("volume", expected.Name, "the expected identity is no longer absent")
		}
		if err != nil {
			return Result{}, err
		}
		if !reflect.DeepEqual(current, expected) {
			return Result{}, staleStack("volume", expected.Name, "saved volume configuration or attachment changed")
		}
	}
	for _, network := range networks {
		if targets.networkNew[network.Name] {
			_, err := s.Store.ResolveNetwork(ctx, network.Name)
			if errors.Is(err, identifier.ErrNotFound) {
				continue
			}
			if err != nil {
				return Result{}, err
			}
			return Result{}, staleStack("network", network.Name, "the expected identity is no longer absent")
		}
		current, err := s.Store.ResolveNetwork(ctx, network.ID)
		if err != nil {
			return Result{}, err
		}
		if current != network {
			return Result{}, staleStack("network", network.Name, "saved network configuration changed")
		}
	}
	for networkID, expected := range targets.linkChecks {
		current, err := s.Store.NetworkLink(ctx, networkID)
		if expected == nil {
			if errors.Is(err, identifier.ErrNotFound) {
				continue
			}
			if err != nil {
				return Result{}, err
			}
			return Result{}, staleStack("network link", current.ExternalInterface, "the expected identity is no longer absent")
		}
		if err != nil {
			return Result{}, err
		}
		if !reflect.DeepEqual(current, *expected) {
			return Result{}, staleStack("network link", expected.ExternalInterface, "saved link configuration or ownership changed")
		}
	}

	deviceMachines, err := s.planDeviceUpdates(ctx, config, targets, request)
	if err != nil {
		return Result{}, err
	}
	hardwareChanged := make(map[string]bool, len(order))
	hardwareRuntime, hasHardwareRuntime := s.Runtime.(interface {
		UpdateMachineHardware(context.Context, string, string, lifecycle.StackMachineHardware, lifecycle.StackMachineHardware) (domain.Machine, error)
	})
	plans := make(map[string]stackMachineNICPlan, len(order))
	resourcePlans := make(map[string]stackMachineResourcePlan, len(order))
	recycles := make(map[string]bool, len(order))
	var restartMachines []string
	for _, name := range order {
		target, targetOK := targets.machines[name]
		resolved, resolvedOK := request.Machines[name]
		if !targetOK || !resolvedOK || resolved.Spec.ID != target.ID || resolved.Spec.Name != name || resolved.Spec.Stack != config.Name || resolved.Image.ID != resolved.Spec.Image.ID {
			return Result{}, invalidStackOperation("resolved machine targets are incomplete or inconsistent")
		}
		accelerator, parseErr := acceleration.Parse(string(resolved.Accelerator))
		if parseErr != nil {
			return Result{}, invalidStackOperationCause(fmt.Sprintf("resolved accelerator for machine %q is invalid", name), parseErr)
		}
		resolved.Accelerator = accelerator
		if config.Version == FormatVersionV1 {
			var saved domain.Machine
			if target.existing != nil {
				saved = *target.existing
			}
			resolved.Spec.NICs, err = domain.ReconcileNamedNICs(name, resolved.Spec.NICs, saved.NICs)
			if err != nil {
				return Result{}, err
			}
			resolved.Volumes, err = domain.ReconcileNamedVolumes(name, resolved.Volumes, saved.Volumes)
			if err != nil {
				return Result{}, err
			}
		}
		request.Machines[name] = resolved
		if target.existing != nil {
			hardwareChanged[name] = !sameDeviceAttachments(resolved.Devices, updatedDeviceAttachments(target.existing.Devices, request.DeviceUpdates)) || !sameVolumeAttachments(resolved.Volumes, target.existing.Volumes)
			if hardwareChanged[name] && !hasHardwareRuntime {
				return Result{}, invalidStackOperation("stack runtime cannot update machine hardware")
			}
			plan, planErr := planStackMachineNICs(resolved.Spec, *target.existing)
			if planErr != nil {
				return Result{}, planErr
			}
			if hardwareChanged[name] {
				desired := lifecycle.StackMachineHardware{Devices: resolved.Devices, Volumes: resolved.Volumes, NICs: plan.desired}
				if err := lifecycle.ValidateStackHardware(*target.existing, desired); err != nil {
					return Result{}, err
				}
			}
			resources, resourcePlanErr := planStackMachineResources(resolved.Spec, *target.existing)
			if resourcePlanErr != nil {
				return Result{}, resourcePlanErr
			}
			plans[name] = plan
			resourcePlans[name] = resources
			active := target.existing.State == domain.MachineRunning || target.existing.State == domain.MachineFrozen
			currentAccelerator, acceleratorErr := savedAccelerator(*target.existing)
			if acceleratorErr != nil {
				return Result{}, acceleratorErr
			}
			recycles[name] = plan.recycle || active && (resources.changed || hardwareChanged[name] || currentAccelerator != resolved.Accelerator || deviceMachines[name])
			if recycles[name] {
				restartMachines = append(restartMachines, name)
			}
		}

		current, err := s.Store.Resolve(ctx, name)
		if target.existing == nil {
			if errors.Is(err, identifier.ErrNotFound) {
				continue
			}
			if err != nil {
				return Result{}, err
			}
			return Result{}, staleStack("machine", name, "the expected identity is no longer absent")
		}
		if err != nil {
			return Result{}, err
		}
		if current.ID != target.ID || current.Stack != config.Name || current.State != target.existing.State {
			return Result{}, staleStack("machine", name, "saved identity, ownership, or lifecycle state changed")
		}
		expected := resolved.Spec
		expected.NICs = append([]domain.MachineNIC(nil), target.existing.NICs...)
		expected.BootOrder = slices.Clone(target.existing.BootOrder)
		expected.CPUs = target.existing.CPUs
		expected.HugetlbBacked = target.existing.HugetlbBacked
		expected.MemoryMergeDisabled = target.existing.MemoryMergeDisabled
		expected.TPM = target.existing.TPM
		expected.MemoryMiB = target.existing.MemoryMiB
		expected.MachineType = target.existing.MachineType
		if _, different := machinespec.FirstMachineDifference(expected, current); different {
			return Result{}, staleStack("machine", name, "saved machine configuration changed")
		}
		if !reflect.DeepEqual(current.Runtime, target.existing.Runtime) || !reflect.DeepEqual(current.Hardware, target.existing.Hardware) {
			return Result{}, staleStack("machine", name, "saved machine runtime changed")
		}
	}
	if len(restartMachines) != 0 && !request.RestartAuthorized {
		return Result{}, &GuestRestartRequiredError{Machines: append([]string(nil), restartMachines...)}
	}

	if s.Runtime == nil {
		return Result{}, invalidStackOperation("stack runtime is unavailable")
	}
	for _, networkName := range SortedKeys(targets.links) {
		link := targets.links[networkName]
		if err := s.Runtime.PreflightNetworkLink(ctx, link.Network, link.Interface, config.Name, config.Source); err != nil {
			return Result{}, err
		}
	}
	registeredAt := s.Now
	if registeredAt == nil {
		registeredAt = time.Now
	}
	registrationTime := registeredAt().UTC()
	if err := s.Store.UpsertStackRegistration(ctx, domain.StackRegistration{
		Name: config.Name, Source: config.Source, SourceDigest: config.SourceDigest, SSHKeyID: request.SSHKeyID,
		MachineOrder: append([]string(nil), order...), CreatedAt: registrationTime, UpdatedAt: registrationTime,
	}); err != nil {
		return Result{}, err
	}

	result := Result{}
	for _, localName := range SortedKeys(targets.volumes) {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !targets.volumeEnsure[localName] {
			continue
		}
		ensured, err := s.Runtime.EnsureVolume(ctx, targets.volumes[localName])
		if err != nil {
			return result, err
		}
		if targets.volumeNew[localName] || targets.volumes[localName].Phase != domain.VolumeReady {
			result.ResourceIDs = append(result.ResourceIDs, ensured.ID)
		}
	}
	createdNetworks := make([]domain.Network, 0, len(networks))
	for _, network := range networks {
		if err := ctx.Err(); err != nil {
			return result, cleanupStackNetworkSetup(ctx, s.Runtime, createdNetworks, nil, config, err)
		}
		if !targets.networkNew[network.Name] {
			continue
		}
		if err := s.Runtime.CreateNetwork(ctx, network); err != nil {
			return result, cleanupStackNetworkSetup(ctx, s.Runtime, createdNetworks, nil, config, err)
		}
		createdNetworks = append(createdNetworks, network)
		result.ResourceIDs = append(result.ResourceIDs, network.ID)
	}
	createdLinks := make([]domain.Network, 0, len(targets.links))
	for _, networkName := range SortedKeys(targets.links) {
		if err := ctx.Err(); err != nil {
			return result, cleanupStackNetworkSetup(ctx, s.Runtime, createdNetworks, createdLinks, config, err)
		}
		target := targets.links[networkName]
		link, err := s.Runtime.EnsureNetworkLink(ctx, target.Network, target.Interface, config.Name, config.Source)
		if err != nil {
			return result, cleanupStackNetworkSetup(ctx, s.Runtime, createdNetworks, createdLinks, config, err)
		}
		if target.existing == nil {
			createdLinks = append(createdLinks, target.Network)
			result.ResourceIDs = append(result.ResourceIDs, link.ID)
		}
	}

	// Shared devices must switch only after every attached guest is stopped.
	// Stop dependents first, then resume the normal dependency-ordered starts.
	stoppedForDevice := make(map[string]domain.Machine)
	for i := len(order) - 1; i >= 0; i-- {
		name := order[i]
		if !deviceMachines[name] || !recycles[name] {
			continue
		}
		var stopped domain.Machine
		if request.ForceRestart {
			stopped, err = s.Runtime.KillMachine(ctx, targets.machines[name].ID)
		} else {
			stopped, err = s.Runtime.StopMachine(ctx, targets.machines[name].ID)
		}
		if err != nil {
			return result, err
		}
		stoppedForDevice[name] = stopped
	}
	if len(request.DeviceUpdates) != 0 {
		if err := s.Store.UpdateDeviceImages(ctx, config.Name, request.DeviceUpdates); err != nil {
			return result, err
		}
	}

	for _, name := range order {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		target := targets.machines[name]
		resolved := request.Machines[name]
		var machine domain.Machine
		changed := false
		if target.existing == nil {
			machine, err = s.Runtime.CreateMachine(ctx, resolved)
			if err != nil {
				return result, err
			}
			result.ResourceIDs = append(result.ResourceIDs, machine.ID)
			changed = true
		} else {
			plan := plans[name]
			resources := resourcePlans[name]
			machine = *target.existing
			if stopped, ok := stoppedForDevice[name]; ok {
				machine = stopped
				changed = true
			} else if recycles[name] {
				if request.ForceRestart {
					machine, err = s.Runtime.KillMachine(ctx, target.ID)
				} else {
					machine, err = s.Runtime.StopMachine(ctx, target.ID)
				}
				if err != nil {
					return result, err
				}
				changed = true
			}
			if hardwareChanged[name] {
				expected := lifecycle.StackMachineHardware{Devices: updatedDeviceAttachments(target.existing.Devices, request.DeviceUpdates), Volumes: target.existing.Volumes, NICs: target.existing.NICs}
				desired := lifecycle.StackMachineHardware{Devices: resolved.Devices, Volumes: resolved.Volumes, NICs: plan.desired}
				machine, err = hardwareRuntime.UpdateMachineHardware(ctx, target.ID, config.Name, expected, desired)
				if err != nil {
					return result, err
				}
				changed = true
			}
			if !slices.Equal(target.existing.BootOrder, resolved.Spec.BootOrder) {
				machine, err = s.Runtime.UpdateMachineBootOrder(ctx, target.ID, config.Name, target.existing.BootOrder, resolved.Spec.BootOrder)
				if err != nil {
					return result, err
				}
				changed = true
			}
			if resources.changed {
				machine, err = s.Runtime.UpdateMachineResources(ctx, target.ID, config.Name, resources.expected, resources.desired)
				if err != nil {
					return result, err
				}
				changed = true
			}
			if plan.membershipChanged && !hardwareChanged[name] {
				if machine.State == domain.MachineStopped {
					machine, err = s.Runtime.UpdateMachineNetworks(ctx, target.ID, config.Name, target.existing.NICs, plan.desired)
					if err != nil {
						return result, err
					}
					changed = true
				} else {
					for _, nic := range plan.additions {
						machine, err = s.Runtime.AttachMachineNetwork(ctx, target.ID, config.Name, nic)
						if err != nil {
							return result, err
						}
					}
					changed = len(plan.additions) != 0
				}
			}
		}
		powerTargetID := ""
		if powerTargetName := config.VMs[name].PowerTarget; powerTargetName != "" {
			powerTarget, ok := targets.machines[powerTargetName]
			if !ok {
				return result, invalidStackOperation("resolved power target is unavailable")
			}
			powerTargetID = powerTarget.ID
		}
		if err := s.Runtime.ConfigurePowerBinding(ctx, target.ID, powerTargetID); err != nil {
			if target.existing == nil {
				return result, cleanupNewStackMachine(ctx, s.Runtime, machine.ID, err)
			}
			return result, err
		}
		if machine.State == domain.MachineStopped {
			machine, err = s.Runtime.StartMachine(ctx, target.ID, resolved.WaitReady, resolved.Accelerator)
			if err != nil {
				if target.existing == nil && !errors.Is(err, lifecycle.ErrRuntimeStateDisagreement) {
					return result, cleanupNewStackMachine(ctx, s.Runtime, target.ID, err)
				}
				return result, err
			}
			changed = true
		}
		if target.existing != nil && changed {
			result.ResourceIDs = append(result.ResourceIDs, machine.ID)
		}
		if resolved.WaitReady {
			if err := s.Runtime.WaitMachineReady(ctx, target.ID, resolved.ReadyTimeout); err != nil {
				return result, err
			}
		}
	}

	if err := s.Runtime.InspectNetworkExports(ctx, request.Config); err != nil {
		return result, err
	}
	if err := s.Store.SetStackDeviceLifecycle(ctx, config.Name, true); err != nil {
		return result, err
	}
	return result, nil
}

// Compare only declarative data-volume intent. BMC-managed media belongs to
// the power binding, not the stack manifest; reconciliation must leave those
// attachments in place for the existing machine's next start.
func sameVolumeAttachments(declared, attached []domain.VolumeAttachment) bool {
	if hasNamedVolumes(declared) || hasNamedVolumes(attached) {
		byName := make(map[string]domain.VolumeAttachment)
		for _, volume := range attached {
			if volume.Type == domain.VolumeTypeMedia {
				continue
			}
			if volume.AttachmentName == "" {
				return false
			}
			if _, duplicate := byName[volume.AttachmentName]; duplicate {
				return false
			}
			byName[volume.AttachmentName] = volume
		}
		if len(declared) != len(byName) {
			return false
		}
		for _, volume := range declared {
			saved, exists := byName[volume.AttachmentName]
			if !exists || saved.VolumeID != volume.VolumeID || saved.ReadOnly != volume.ReadOnly || domain.EffectiveDiskController(saved.Controller) != domain.EffectiveDiskController(volume.Controller) {
				return false
			}
			delete(byName, volume.AttachmentName)
		}
		return len(byName) == 0
	}
	index := 0
	for _, volume := range attached {
		if volume.Type == domain.VolumeTypeMedia {
			continue
		}
		if index >= len(declared) || declared[index].VolumeID != volume.VolumeID || declared[index].ReadOnly != volume.ReadOnly || domain.EffectiveDiskController(declared[index].Controller) != domain.EffectiveDiskController(volume.Controller) {
			return false
		}
		index++
	}
	return index == len(declared)
}

func hasNamedVolumes(volumes []domain.VolumeAttachment) bool {
	for _, volume := range volumes {
		if volume.AttachmentName != "" {
			return true
		}
	}
	return false
}

func savedAccelerator(machine domain.Machine) (acceleration.Policy, error) {
	if machine.Runtime == nil {
		return acceleration.Auto, nil
	}
	policy, err := acceleration.Parse(string(machine.Runtime.Accelerator))
	if err != nil {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "saved machine accelerator policy is invalid",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved accelerator", Value: string(machine.Runtime.Accelerator)}},
			Cause:  err,
		}
	}
	return policy, nil
}

func cleanupStackNetworkSetup(ctx context.Context, runtime Runtime, createdNetworks, createdLinks []domain.Network, config Config, primary error) error {
	cleanupCtx := context.WithoutCancel(ctx)
	failedLinks := make(map[string]struct{})
	var cleanup []error
	options := DownOptions{Source: config.Source}
	for index := len(createdLinks) - 1; index >= 0; index-- {
		network := createdLinks[index]
		if err := runtime.RemoveNetworkLink(cleanupCtx, network, config.Name, options); err != nil {
			failedLinks[network.ID] = struct{}{}
			cleanup = append(cleanup, fmt.Errorf("remove newly created link for network %q: %w", network.Name, err))
		}
	}
	for index := len(createdNetworks) - 1; index >= 0; index-- {
		network := createdNetworks[index]
		if _, blocked := failedLinks[network.ID]; blocked {
			continue
		}
		if err := runtime.DestroyNetwork(cleanupCtx, network, options); err != nil {
			cleanup = append(cleanup, fmt.Errorf("remove newly created network %q: %w", network.Name, err))
		}
	}
	if len(cleanup) == 0 {
		return primary
	}
	return diagnostic.WithRelated(primary, errors.Join(cleanup...))
}

func cleanupNewStackMachine(ctx context.Context, runtime Runtime, target string, primary error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), vmdconfig.Default().CleanupTimeout)
	defer cancel()
	if _, err := runtime.DestroyMachine(cleanupCtx, target); err != nil {
		return diagnostic.WithRelated(primary, fmt.Errorf("remove incomplete stack machine: %w", err))
	}
	return primary
}

type stackMachineNICPlan struct {
	desired           []domain.MachineNIC
	additions         []domain.MachineNIC
	membershipChanged bool
	recycle           bool
}

type stackMachineResourcePlan struct {
	expected MachineResources
	desired  MachineResources
	changed  bool
}

func planStackMachineResources(spec machinespec.ResolvedMachineSpec, machine domain.Machine) (stackMachineResourcePlan, error) {
	plan := stackMachineResourcePlan{
		expected: MachineResources{QEMU: machine.QEMU, MachineType: machine.MachineType, CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, HugetlbBacked: machine.HugetlbBacked, MemoryMergeDisabled: machine.MemoryMergeDisabled, TPM: machine.TPM},
		desired:  MachineResources{MachineType: spec.MachineType, CPUs: spec.CPUs, MemoryMiB: spec.MemoryMiB, HugetlbBacked: spec.HugetlbBacked, MemoryMergeDisabled: spec.MemoryMergeDisabled, TPM: spec.TPM},
	}
	plan.desired.QEMU = machine.QEMU
	if spec.Platform != nil {
		identity := spec.Platform.Runtime
		plan.desired.QEMU = &identity
	}
	withoutNICChange := spec
	withoutNICChange.NICs = append([]domain.MachineNIC(nil), machine.NICs...)
	for _, field := range machinespec.MachineDifferences(withoutNICChange, machine) {
		switch stackDiffEffectForMachineField(field) {
		case stackDiffRestart:
			if field != machinespec.FieldHugetlbBacked && field != machinespec.FieldMemoryMerge && field != machinespec.FieldTPM && field != machinespec.FieldCPUs && field != machinespec.FieldMemory && field != machinespec.FieldMachineType {
				return stackMachineResourcePlan{}, invalidStackOperation(fmt.Sprintf("restart-mutable field %q has no stack reconciler", field))
			}
		case stackDiffRecreate:
			return stackMachineResourcePlan{}, machineChanged(machine.Name, machineDriftLabel(field))
		case stackDiffReconcile:
			if field != machinespec.FieldBootOrder {
				return stackMachineResourcePlan{}, invalidStackOperation(fmt.Sprintf("reconcile-mutable field %q has no stack reconciler", field))
			}
		case stackDiffNone:
			return stackMachineResourcePlan{}, invalidStackOperation(fmt.Sprintf("machine field %q has incompatible stack diff effect %q", field, stackDiffEffectForMachineField(field)))
		default:
			return stackMachineResourcePlan{}, invalidStackOperation(fmt.Sprintf("machine field %q has an unknown stack diff effect", field))
		}
	}
	// Binding a legacy registration to its resolved runtime must not restart a
	// running guest by itself. A stopped guest consumes the prepared identity
	// before its next launch; a real resource change can also apply it on restart.
	withoutRuntimeChange := plan.desired
	withoutRuntimeChange.QEMU = plan.expected.QEMU
	if machine.State != domain.MachineStopped && reflect.DeepEqual(plan.expected, withoutRuntimeChange) {
		plan.desired.QEMU = plan.expected.QEMU
	}
	plan.changed = !reflect.DeepEqual(plan.expected, plan.desired)
	return plan, nil
}

// planStackMachineNICs is intentionally private to stack-up. It accepts only
// membership changes while retaining identities and logical slots regardless
// of their position in the YAML list.
func planStackMachineNICs(spec machinespec.ResolvedMachineSpec, machine domain.Machine) (stackMachineNICPlan, error) {
	for _, nic := range append(append([]domain.MachineNIC(nil), spec.NICs...), machine.NICs...) {
		if nic.AttachmentName != "" {
			return planNamedStackMachineNICs(spec, machine)
		}
	}
	currentByNetwork := make(map[string]int, len(machine.NICs))
	for index, nic := range machine.NICs {
		currentByNetwork[nic.NetworkID] = index
	}
	plan := stackMachineNICPlan{desired: make([]domain.MachineNIC, 0, len(spec.NICs))}
	retained := make(map[string]struct{}, len(machine.NICs))
	usedSlots := make(map[int]struct{}, len(spec.NICs))
	for _, requested := range spec.NICs {
		currentIndex, exists := currentByNetwork[requested.NetworkID]
		if !exists {
			plan.additions = append(plan.additions, requested)
			continue
		}
		current := machine.NICs[currentIndex]
		if !sameStackNICConfiguration(current, requested) {
			return stackMachineNICPlan{}, unsupportedStackNICChange(machine.Name, "an existing NIC's network, MAC, or IP metadata changed")
		}
		plan.desired = append(plan.desired, current)
		retained[current.NetworkID] = struct{}{}
		usedSlots[current.Slot] = struct{}{}
	}

	for index := range plan.additions {
		nic := &plan.additions[index]
		nic.AttachmentID = nic.NetworkID
		if nic.AttachmentID == "" {
			nic.AttachmentID = nic.NetworkName
		}
		nic.Slot = lowestFreeStackNICSlot(usedSlots)

		usedSlots[nic.Slot] = struct{}{}
		plan.desired = append(plan.desired, *nic)
	}

	removed := len(retained) != len(machine.NICs)
	plan.membershipChanged = removed || len(plan.additions) != 0
	active := machine.State == domain.MachineRunning || machine.State == domain.MachineFrozen
	nativeAddition := false
	for _, nic := range plan.additions {
		nativeAddition = nativeAddition || nic.NativeDevice != ""
	}
	plan.recycle = active && (removed || nativeAddition || hasPreparedStackNIC(machine) || len(plan.additions) != 0 && !stackMachineCanAttachLive(machine))
	if active && machine.Runtime != nil && machine.Runtime.Hardware != nil && len(plan.additions) > pciplan.LiveCapacity(machine.Runtime.Hardware) {
		plan.recycle = true
	}
	return plan, nil
}

func planNamedStackMachineNICs(spec machinespec.ResolvedMachineSpec, machine domain.Machine) (stackMachineNICPlan, error) {
	desired, err := domain.ReconcileNamedNICs(machine.Name, spec.NICs, machine.NICs)
	if err != nil {
		return stackMachineNICPlan{}, err
	}
	current := make(map[string]domain.MachineNIC, len(machine.NICs))
	for _, nic := range machine.NICs {
		current[nic.AttachmentID] = nic
	}
	plan := stackMachineNICPlan{desired: desired}
	for _, nic := range desired {
		if saved, exists := current[nic.AttachmentID]; exists {
			if !sameStackNICConfiguration(saved, nic) {
				return stackMachineNICPlan{}, unsupportedStackNICChange(machine.Name, "an existing named NIC's network, MAC, or IP metadata changed")
			}
			delete(current, nic.AttachmentID)
		} else {
			plan.additions = append(plan.additions, nic)
		}
	}
	removed := len(current) != 0
	plan.membershipChanged = removed || len(plan.additions) != 0
	nativeAddition := false
	for _, nic := range plan.additions {
		nativeAddition = nativeAddition || nic.NativeDevice != ""
	}
	active := machine.State == domain.MachineRunning || machine.State == domain.MachineFrozen
	plan.recycle = active && (removed || nativeAddition || hasPreparedStackNIC(machine) || len(plan.additions) != 0 && !stackMachineCanAttachLive(machine))
	if active && machine.Runtime != nil && machine.Runtime.Hardware != nil && len(plan.additions) > pciplan.LiveCapacity(machine.Runtime.Hardware) {
		plan.recycle = true
	}
	return plan, nil
}

func sameStackNICConfiguration(current, requested domain.MachineNIC) bool {
	return current.NativeDevice == requested.NativeDevice && current.NetworkID == requested.NetworkID && current.NetworkName == requested.NetworkName &&
		current.MAC == requested.MAC && current.IP == requested.IP
}

func lowestFreeStackNICSlot(used map[int]struct{}) int {
	for slot := 0; ; slot++ {
		if _, exists := used[slot]; !exists {
			return slot
		}
	}
}

func hasPreparedStackNIC(machine domain.Machine) bool {
	if machine.Runtime == nil {
		return false
	}
	for _, nic := range machine.Runtime.NICs {
		if nic.Phase == domain.RuntimeNICPrepared {
			return true
		}
	}
	return false
}

func stackMachineCanAttachLive(machine domain.Machine) bool {
	if machine.State != domain.MachineRunning || machine.Runtime == nil || machine.Runtime.NetworkTopologyVersion != pciplan.NetworkTopologyVersion || machine.Runtime.Hardware == nil {
		return false
	}
	if machine.Arch != "" && machine.Arch != "x86_64" && machine.Arch != "amd64" {
		return false
	}
	if !domain.IsQ35(machine.MachineType) {
		return false
	}
	return machine.NICModel == "" || machine.NICModel == "virtio-net-pci"
}

func unsupportedStackNICChange(machine, change string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "stack machine network change cannot be reconciled",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "unsupported change", Value: change}},
		Hint:   "only append new NICs or remove existing NICs; run 'vm stack down' before applying other network changes",
	}
}
