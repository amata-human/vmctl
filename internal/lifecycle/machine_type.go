// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func (s MachineService) SetMachineType(ctx context.Context, target, machineType string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Machine, error) {
		machine, err := s.store.Resolve(ctx, id)
		if err != nil {
			return domain.Machine{}, err
		}
		if machine.State != domain.MachineStopped || machine.Runtime != nil || machine.BootIntent != nil {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine type can only be changed while the machine is stopped", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: "stop the machine and finish any pending power operation before changing its machine type"}
		}
		pinner, ok := s.transitions.Backend.(interface {
			PinMachine(context.Context, domain.Machine) (domain.Machine, error)
		})
		if !ok {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine type selection is unavailable"}
		}
		machine.MachineType = machineType
		machine.QEMU = nil
		selected, err := pinner.PinMachine(ctx, machine)
		if err != nil {
			return domain.Machine{}, err
		}
		return s.store.Update(ctx, id, func(current *domain.Machine) error {
			current.MachineType = selected.MachineType
			current.QEMU = selected.QEMU
			return nil
		})
	})
}
