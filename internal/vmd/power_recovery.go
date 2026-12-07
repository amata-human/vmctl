// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// Recover resumes durable work without requiring a BMC client to reconnect.
func (b *PowerBroker) Recover(ctx context.Context) error {
	directories, err := b.Registry.Directories()
	if err != nil {
		return err
	}
	var failures []error
	for _, directory := range directories {
		config := vmdconfig.Default()
		if registry, ok := b.Registry.(StateConfigurationRegistry); ok {
			config, err = registry.Configuration(directory)
			if err != nil {
				failures = append(failures, err)
				continue
			}
		}
		if err := b.recoverDirectory(ctx, directory, config); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (b *PowerBroker) recoverDirectory(ctx context.Context, directory string, config vmdconfig.VMDConfig) (returnErr error) {
	// A removed registration must not recreate an empty database.
	if _, err := os.Stat(filepath.Join(directory, "state.db")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	store, release, err := openPowerStore(b.OpenStore, directory, config)
	if err != nil {
		return err
	}
	defer func() {
		if err := release(); err != nil {
			returnErr = retainCleanup(returnErr, err)
		}
	}()
	bindings, err := store.ListPowerBindings(ctx)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		releaseTarget, err := b.acquireTarget(ctx, binding.TargetMachineID)
		if err != nil {
			return err
		}
		operation, err := store.ActivePowerOperation(ctx, binding.TargetMachineID)
		if errors.Is(err, identifier.ErrNotFound) {
			releaseTarget()
			continue
		}
		if err != nil {
			releaseTarget()
			return err
		}
		if operation.SourceBMCMachineID != binding.BMCMachineID {
			releaseTarget()
			continue
		}
		b.startWorker(resolvedPowerBinding{Directory: directory, Config: config, Binding: binding}, operation, false)
		releaseTarget()
	}
	return nil
}

func (b *PowerBroker) recoverContinuously(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := b.Recover(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("vm daemon: warning: recover BMC power operations; retrying: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
