// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

var ErrMachineResourcesChanged = errors.New("machine resources changed during operation")

type StackMachineResources struct {
	QEMU                *domain.QEMURuntime
	MachineType         string
	CPUs                int
	MemoryMergeDisabled bool
	HugetlbBacked       bool
	TPM                 bool
	MemoryMiB           int
}

// UpdateStackResources replaces the restart-mutable resources of a stopped
// stack-owned machine after stack-up has planned the complete delta.
func (s MachineService) UpdateStackResources(ctx context.Context, target, stack string, expected, desired StackMachineResources) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.updateStackResources(ctx, machineID, stack, expected, desired)
	})
}

func (s MachineService) updateStackResources(ctx context.Context, target, stack string, expected, desired StackMachineResources) (domain.Machine, error) {
	if s.store == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine resource update service is unavailable"}
	}
	if desired.CPUs < 1 || desired.MemoryMiB < 1 {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "planned stack machine resources are invalid",
			Fields: []diagnostic.Field{{Label: "planned CPUs", Value: fmt.Sprint(desired.CPUs)}, {Label: "planned memory", Value: fmt.Sprintf("%d MiB", desired.MemoryMiB)}},
		}
	}
	machine, err := s.store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	if stack == "" || machine.Stack != stack {
		return domain.Machine{}, stackResourceChangeError(machine, stack, expected, "machine ownership changed")
	}
	if machine.State != domain.MachineStopped || machine.Runtime != nil {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "stack machine resources can only be changed while the guest is stopped",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}},
			Hint:   "retry 'vm stack up' so it can reconcile the complete resource change",
		}
	}
	if domain.MachineTypeMatches(desired.MachineType, machine.MachineType, machine.Arch) {
		desired.MachineType = machine.MachineType
	}
	current := StackMachineResources{QEMU: machine.QEMU, MachineType: machine.MachineType, CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, HugetlbBacked: machine.HugetlbBacked, MemoryMergeDisabled: machine.MemoryMergeDisabled, TPM: machine.TPM}
	if reflect.DeepEqual(current, desired) {
		return machine, nil
	}
	if !reflect.DeepEqual(current, expected) {
		return domain.Machine{}, stackResourceChangeError(machine, stack, expected, "saved machine type, CPU, or memory configuration changed")
	}
	return s.store.Update(ctx, machine.ID, func(latest *domain.Machine) error {
		latestResources := StackMachineResources{QEMU: latest.QEMU, MachineType: latest.MachineType, CPUs: latest.CPUs, MemoryMiB: latest.MemoryMiB, HugetlbBacked: latest.HugetlbBacked, MemoryMergeDisabled: latest.MemoryMergeDisabled, TPM: latest.TPM}
		if latest.Stack != stack || latest.State != domain.MachineStopped || latest.Runtime != nil || !reflect.DeepEqual(latestResources, expected) {
			return stackResourceChangeError(*latest, stack, expected, "saved machine state or resources changed")
		}
		latest.MachineType = desired.MachineType
		latest.QEMU = desired.QEMU
		latest.CPUs = desired.CPUs
		latest.MemoryMiB = desired.MemoryMiB
		latest.HugetlbBacked = desired.HugetlbBacked
		latest.MemoryMergeDisabled = desired.MemoryMergeDisabled
		latest.TPM = desired.TPM
		return nil
	})
}

func stackResourceChangeError(machine domain.Machine, stack string, expected StackMachineResources, change string) error {
	fields := []diagnostic.Field{
		{Label: "machine", Value: machine.Name},
		{Label: "expected stack", Value: stack},
		{Label: "saved stack", Value: machine.Stack},
		{Label: "expected CPUs", Value: fmt.Sprint(expected.CPUs)},
		{Label: "saved CPUs", Value: fmt.Sprint(machine.CPUs)},
		{Label: "expected memory", Value: fmt.Sprintf("%d MiB", expected.MemoryMiB)},
		{Label: "saved memory", Value: fmt.Sprintf("%d MiB", machine.MemoryMiB)},
	}
	if !reflect.DeepEqual(machine.QEMU, expected.QEMU) {
		describe := func(identity *domain.QEMURuntime) string {
			if identity == nil {
				return "unbound"
			}
			return fmt.Sprintf("%s (build %s, machine %s, directory %s)", identity.Version, identity.BuildID, identity.MachineType, identity.Directory)
		}
		change = "saved QEMU runtime identity changed"
		fields = append(fields, diagnostic.Field{Label: "expected QEMU runtime", Value: describe(expected.QEMU)}, diagnostic.Field{Label: "saved QEMU runtime", Value: describe(machine.QEMU)})
	}
	fields = append(fields, diagnostic.Field{Label: "change", Value: change})
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "stack machine resources changed during reconciliation", Fields: fields,
		Hint: "inspect the stack and retry 'vm stack up'", Cause: ErrMachineResourcesChanged,
	}
}
