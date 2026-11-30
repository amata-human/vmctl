// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// Tests keep admission and wire fakes, but reserve and recover real durable
// machine intent through the same lifecycle boundary as production.
type storedPowerLifecycle struct{}

func withStoredPowerLifecycle(ctx context.Context, directory string, config vmdconfig.VMDConfig, fn func(lifecycle.MachineService) (domain.Machine, error)) (_ domain.Machine, returnErr error) {
	store, err := state.New(directory, config)
	if err != nil {
		return domain.Machine{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, store.Close()) }()
	return fn(lifecycle.NewMachineService(store, nil, nil, nil, config))
}

func (storedPowerLifecycle) RequestRestart(ctx context.Context, directory, target string, force bool, generation, operationID string, config vmdconfig.VMDConfig) (domain.Machine, error) {
	return withStoredPowerLifecycle(ctx, directory, config, func(s lifecycle.MachineService) (domain.Machine, error) {
		return s.RequestPowerRestart(ctx, target, force, generation, operationID)
	})
}
func (storedPowerLifecycle) RecoverRestart(ctx context.Context, directory string, operation domain.PowerOperation, config vmdconfig.VMDConfig) error {
	_, err := withStoredPowerLifecycle(ctx, directory, config, func(s lifecycle.MachineService) (domain.Machine, error) {
		return domain.Machine{}, s.RecoverPowerRestart(ctx, operation)
	})
	return err
}
func (storedPowerLifecycle) FailOperation(ctx context.Context, directory string, failure lifecycle.PowerFailure, config vmdconfig.VMDConfig) error {
	_, err := withStoredPowerLifecycle(ctx, directory, config, func(s lifecycle.MachineService) (domain.Machine, error) {
		return domain.Machine{}, s.FailPowerOperation(ctx, failure)
	})
	return err
}

func (storedPowerLifecycle) RequestStart(ctx context.Context, directory, target, operationID string, config vmdconfig.VMDConfig) (domain.Machine, error) {
	return withStoredPowerLifecycle(ctx, directory, config, func(s lifecycle.MachineService) (domain.Machine, error) {
		return s.RequestStart(ctx, target, operationID)
	})
}
