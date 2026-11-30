// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// WithCaptureMachine holds the lifecycle claim through capture and publication.
func (s MachineService) WithCaptureMachine(ctx context.Context, target string, capture func(domain.Machine) (domain.Image, error)) (domain.Image, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Image, error) {
		machine, err := s.store.Resolve(ctx, id)
		if err != nil {
			return domain.Image{}, err
		}
		if machine.State != domain.MachineRunning && machine.State != domain.MachineFrozen {
			return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image capture requires a running or frozen machine", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}}
		}
		return capture(machine)
	})
}
