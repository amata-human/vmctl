// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// checkBootIntent is an execution fence, not consumption of the selection.
func (s transitionService) checkBootIntent(ctx context.Context, machine domain.Machine, intentID string) error {
	current, err := s.Store.Resolve(ctx, machine.ID)
	if err != nil {
		return err
	}
	generation := ""
	if machine.Runtime != nil {
		generation = machine.Runtime.Generation
	}
	if _, err := stepBoot(current, bootEvent{Kind: bootExecutionGate, IntentID: intentID, Generation: generation}); err != nil {
		return err
	}
	return s.validateMediaBoot(ctx, current)
}
