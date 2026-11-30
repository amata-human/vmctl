// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"

	"github.com/NVIDIA/vmctl/internal/domain"
)

// RepairCheckpoint recovers metadata from a legacy checkpoint without modifying
// disks or contacting guests. Only metadata is consumed; base content is verified
// against the local immutable image catalog, never inferred from mutable tags.
func (s Service) RepairCheckpoint(ctx context.Context, stack, directory string) (returnErr error) {
	release, err := s.Store.ClaimStackOperation(ctx, stack)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	reg, err := s.Store.StackRegistration(ctx, stack)
	if err != nil {
		return err
	}
	b, err := readBundleManifest(ctx, directory, nil)
	if err != nil {
		return err
	}
	if b.Version != 1 || b.Protection != nil || b.Stack.Name != stack {
		return failure("checkpoint repair requires the original version-1 checkpoint for this stack", nil)
	}
	if reg.SourceDigest != "" && b.Stack.SourceDigest != "" && reg.SourceDigest != b.Stack.SourceDigest {
		return failure("checkpoint stack definition does not match the registered stack", nil)
	}
	all, err := s.Store.List(ctx)
	if err != nil {
		return err
	}
	var machines []domain.Machine
	parents := map[string]domain.Image{}
	imageReferences := map[string]string{}
	verified := map[string]domain.Image{}
	for _, m := range all {
		if m.Stack != stack {
			continue
		}
		if m.Runtime == nil || m.BootIntent != nil || (m.State != domain.MachineRunning && m.State != domain.MachineFrozen) {
			return failure("checkpoint repair requires running or frozen machines without pending boot operations", fmt.Errorf("machine %s", m.Name))
		}
		original, ok := b.Machines[m.Name]
		if !ok || original.Spec.ID != m.ID || original.Spec.Arch != m.Arch || original.Spec.Stack != stack {
			return failure("checkpoint machine identity does not match the live stack", fmt.Errorf("machine %s", m.Name))
		}
		if m.Image != original.Spec.Image && m.Image != m.DiskPath {
			return failure("checkpoint conflicts with an existing image reference", fmt.Errorf("machine %s", m.Name))
		}
		imageReferences[m.ID] = original.Spec.Image
		hash := original.Spec.BackingImageHash
		if m.BackingImageHash != "" && m.BackingImageHash != hash {
			return failure("checkpoint conflicts with an existing pinned base", fmt.Errorf("machine %s", m.Name))
		}
		parent, ok := verified[hash]
		if !ok {
			parent, err = s.resolveBase(ctx, hash, m.Arch)
			if err != nil {
				return err
			}
			verified[hash] = parent
		}
		if parent.Arch != m.Arch {
			return failure("checkpoint base architecture does not match machine", fmt.Errorf("machine %s", m.Name))
		}
		parents[m.ID] = parent
		machines = append(machines, m)
	}
	if len(machines) != len(b.Machines) {
		return failure("checkpoint membership does not match the live stack", nil)
	}
	allDevices, err := s.Store.ListDevices(ctx)
	if err != nil {
		return err
	}
	var devices []domain.VirtualDevice
	for _, d := range allDevices {
		if d.Stack != stack {
			continue
		}
		original, ok := b.Devices[deviceChunkName(stack, d.Name)]
		if !ok || original.Spec.ID != d.ID || original.Spec.Name != d.Name || d.Phase != "ready" || !reflect.DeepEqual(original.Spec.Descriptor, d.Descriptor) || len(original.Spec.Ports) != len(d.Ports) {
			return failure("checkpoint device identity does not match the live stack", fmt.Errorf("device %s", d.Name))
		}
		ports := map[string]domain.DevicePort{}
		for _, p := range original.Spec.Ports {
			ports[p.Name] = p
		}
		for _, p := range d.Ports {
			old, ok := ports[p.Name]
			if !ok || old.BindingID != p.BindingID || old.MachineID != p.MachineID || !reflect.DeepEqual(old.Lifecycle, p.Lifecycle) {
				return failure("checkpoint device attachment does not match the live stack", fmt.Errorf("device %s, port %s", d.Name, p.Name))
			}
		}
		devices = append(devices, d)
	}
	if len(devices) != len(b.Devices) {
		return failure("checkpoint device membership does not match the live stack", nil)
	}
	sort.Slice(machines, func(i, j int) bool { return machines[i].ID < machines[j].ID })
	for _, m := range machines {
		release, err := s.Store.ClaimMachineOperation(ctx, m.ID)
		if err != nil {
			return err
		}
		defer func() { returnErr = errors.Join(returnErr, release()) }()
	}
	bindings, err := checkpointPowerBindings(ctx, directory, b)
	if err != nil {
		return err
	}
	return s.Store.RepairStackCheckpoint(ctx, stack, machines, parents, devices, bindings, imageReferences)
}
