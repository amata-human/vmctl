// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

var ErrMachineBootOrderChanged = errors.New("machine boot order changed during operation")

// UpdateStackBootOrder updates the default for future launches without touching
// the current runtime, BMC selection, or an accepted boot intent. The operation
// claim serializes the change with power operations and boot reservations.
func (s MachineService) UpdateStackBootOrder(ctx context.Context, target, stack string, expected, desired []string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		if s.store == nil {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine boot order update service is unavailable"}
		}
		if err := domain.ValidateBootOrder(target, desired); err != nil {
			return domain.Machine{}, err
		}
		return s.store.Update(ctx, machineID, func(machine *domain.Machine) error {
			if stack == "" || machine.Stack != stack || !slices.Equal(machine.BootOrder, expected) {
				return &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "stack machine boot order changed during reconciliation",
					Fields: []diagnostic.Field{
						{Label: "machine", Value: machine.Name},
						{Label: "expected stack", Value: stack},
						{Label: "saved stack", Value: machine.Stack},
						{Label: "expected boot order", Value: fmt.Sprint(expected)},
						{Label: "saved boot order", Value: fmt.Sprint(machine.BootOrder)},
					},
					Hint: "inspect the stack and retry 'vm stack up'", Cause: ErrMachineBootOrderChanged,
				}
			}
			machine.BootOrder = slices.Clone(desired)
			return nil
		})
	})
}
