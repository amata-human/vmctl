// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/media"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

// requestRecovery owns the ordering and failure boundary for a foreground pass.
// Resource services retain their operation claims and revalidate saved state.
type requestRecovery struct {
	// Daemon requests recover only their targets; background workers own sweeps.
	// Resource services still validate mutations under their operation claims.
	daemonManaged  bool
	store          *state.Store
	recoverMachine func(context.Context, string) error
	media          media.Service
	stacks         vmstack.StackService
	devices        *device.Service
	anchor         func(context.Context, string) error
	validateAnchor func(context.Context, string) error
	timeout        time.Duration
	linkNetwork    func(context.Context, string) (domain.Network, error)
}

type recoveryTargets struct {
	// Repair operations own cleanup under their claims; diagnostic reads must
	// remain accessible without replaying broken target intent.
	skipTargetRecovery bool
	endpoint           domain.PublicationEndpoint
	link               string
	machines           []string
	networks           []string
	volumes            []string
	stack              string
	exact              bool
}

type recoveryItem struct {
	selected bool
	run      func(context.Context) error
}

type requestRecoveryDone struct{}

func (r requestRecovery) before(ctx context.Context, targets recoveryTargets) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.daemonManaged {
		return r.beforeTargets(ctx, targets)
	}
	machineIDs := map[string]bool{}
	networkIDs := map[string]bool{}
	volumeIDs := map[string]bool{}
	for _, target := range targets.machines {
		var machine domain.Machine
		var err error
		if targets.exact {
			machine, err = r.store.MachineByID(ctx, target)
		} else {
			machine, err = r.store.Resolve(ctx, target)
		}
		if err != nil {
			return err
		}
		machineIDs[machine.ID] = true
	}
	for _, target := range targets.networks {
		network, err := r.store.ResolveNetwork(ctx, target)
		if err != nil {
			return err
		}
		networkIDs[network.ID] = true
	}
	for _, target := range targets.volumes {
		volume, err := r.store.ResolveVolume(ctx, target)
		if err != nil {
			return err
		}
		volumeIDs[volume.ID] = true
	}
	if targets.link != "" {
		network, err := r.linkNetwork(ctx, targets.link)
		if err != nil {
			return err
		}
		networkIDs[network.ID] = true
	}
	selectedStack := func(stack string) bool { return targets.stack != "" && stack == targets.stack }
	var items []recoveryItem
	var anchors []recoveryItem
	// Inventory failures are represented as work too, so unrelated inventory
	// cannot prevent other resource kinds or the requested operation from running.
	inventoryFailure := func(err error, selected bool) {
		if err != nil {
			items = append(items, recoveryItem{selected, func(context.Context) error { return err }})
		}
	}
	machines, err := r.store.List(ctx)
	uncertainMachines := err != nil
	inventoryFailure(err, len(machineIDs) != 0 || targets.stack != "")
	for _, machine := range machines {
		for _, publication := range machine.Publications {
			if targets.endpoint == publication.Endpoint() {
				machineIDs[machine.ID] = true
			}
		}
		if selectedStack(machine.Stack) {
			machineIDs[machine.ID] = true
		}
	}
	// A selected machine's network dependencies must follow its recovery, never
	// run as unrelated cleanup before runtime discovery.
	for _, machine := range machines {
		if !machineIDs[machine.ID] {
			continue
		}
		for _, nic := range machine.NICs {
			networkIDs[nic.NetworkID] = true
		}
		if machine.Runtime != nil {
			for _, nic := range machine.Runtime.NICs {
				networkIDs[nic.NetworkID] = true
			}
		}
	}
	volumes, err := r.store.ListVolumes(ctx)
	inventoryFailure(err, len(volumeIDs) != 0 || len(machineIDs) != 0 || targets.stack != "")
	for _, volume := range volumes {
		if volume.Type != domain.VolumeTypeMedia || volume.Phase == domain.VolumeReady {
			continue
		}
		selected := volumeIDs[volume.ID] || machineIDs[volume.OwnerTargetID] || machineIDs[volume.OwnerBMCMachineID] || selectedStack(volume.Stack)
		items = append(items, recoveryItem{selected, func(ctx context.Context) error { return r.media.ReconcileVolume(ctx, volume) }})
	}

	devices, err := r.devices.List(ctx)
	inventoryFailure(err, targets.stack != "" || len(machineIDs) != 0)
	selectedDevices := map[string]bool{}
	for _, d := range devices {
		selected := selectedStack(d.Stack)
		for _, port := range d.Ports {
			selected = selected || machineIDs[port.MachineID]
		}
		selectedDevices[d.ID] = selected
	}
	plans, err := r.store.ListStackTeardowns(ctx)
	inventoryFailure(err, targets.stack != "" || len(machineIDs) != 0 || len(networkIDs) != 0 || len(volumeIDs) != 0)
	for _, plan := range plans {
		selected := selectedStack(plan.Stack)
		for _, id := range plan.Machines {
			selected = selected || machineIDs[id]
		}
		for _, id := range plan.Networks {
			selected = selected || networkIDs[id]
		}
		for _, id := range plan.Devices {
			selected = selected || selectedDevices[id]
		}
		for _, id := range plan.Volumes {
			selected = selected || volumeIDs[id]
		}
		items = append(items, recoveryItem{selected, func(ctx context.Context) error { return r.stacks.ReconcileStack(ctx, plan.Stack) }})
	}

	for _, d := range devices {
		if d.Phase != "deleting" {
			continue
		}
		items = append(items, recoveryItem{selectedDevices[d.ID], func(ctx context.Context) error { return r.devices.Remove(ctx, d.ID) }})
	}

	for _, machine := range machines {
		items = append(items, recoveryItem{machineIDs[machine.ID], func(ctx context.Context) error {
			err := r.recoverMachine(ctx, machine.ID)
			if err != nil || ctx.Err() != nil {
				uncertainMachines = true
			}
			return err
		}})
	}
	if r.anchor != nil || r.validateAnchor != nil {
		networks, err := r.store.ListNetworks(ctx)
		inventoryFailure(err, len(networkIDs) != 0 || targets.stack != "")
		for _, network := range networks {
			if network.NamespacePID < 1 {
				continue
			}
			selected := networkIDs[network.ID] || selectedStack(network.Stack)
			anchors = append(anchors, recoveryItem{selected, func(ctx context.Context) error {
				if uncertainMachines || r.anchor == nil {
					if selected && r.validateAnchor != nil {
						return r.validateAnchor(ctx, network.ID)
					}
					return nil
				}
				return r.anchor(ctx, network.ID)
			}})
		}
	}
	if targets.skipTargetRecovery {
		unrelated := make([]recoveryItem, 0, len(items))
		for _, item := range items {
			if !item.selected {
				unrelated = append(unrelated, item)
			}
		}
		items = unrelated
	}
	if err := runRequestRecovery(ctx, items, r.timeout); err != nil {
		return err
	}
	// All machine discovery precedes anchor cleanup, including selected
	// machines whose surviving runtime may reveal additional network consumers.
	// A repair or diagnostic request leaves its target uncertain until its own
	// operation runs, so defer anchor maintenance to a later pass.
	if targets.skipTargetRecovery {
		return nil
	}
	return runRequestRecovery(ctx, anchors, r.timeout)
}

// beforeTargets performs focused recovery without constructing a global work
// inventory. Repair and diagnostic requests must remain available even when
// saved target intent cannot be replayed.
func (r requestRecovery) beforeTargets(ctx context.Context, targets recoveryTargets) error {
	if targets.skipTargetRecovery {
		return nil
	}
	var items []recoveryItem
	if targets.stack != "" {
		if err := runRequestRecovery(ctx, []recoveryItem{{true, func(ctx context.Context) error {
			return r.stacks.ReconcileStack(ctx, targets.stack)
		}}}, r.timeout); err != nil {
			return err
		}
	}
	var machines []domain.Machine
	seenMachines := map[string]bool{}
	addMachine := func(machine domain.Machine) {
		if !seenMachines[machine.ID] {
			seenMachines[machine.ID] = true
			machines = append(machines, machine)
		}
	}
	for _, target := range targets.machines {
		var machine domain.Machine
		var err error
		if targets.exact {
			machine, err = r.store.MachineByID(ctx, target)
		} else {
			machine, err = r.store.Resolve(ctx, target)
		}
		if err != nil {
			return err
		}
		addMachine(machine)
	}
	if targets.stack != "" {
		selected, err := r.store.MachinesByStack(ctx, targets.stack)
		if err != nil {
			return err
		}
		for _, machine := range selected {
			addMachine(machine)
		}
	}
	if targets.endpoint.Port != 0 {
		selected, err := r.store.MachinesByPublicationEndpoint(ctx, targets.endpoint)
		if err != nil {
			return err
		}
		for _, machine := range selected {
			addMachine(machine)
		}
	}
	seenVolumes := map[string]bool{}
	addVolume := func(volume domain.Volume) {
		if volume.Type == domain.VolumeTypeMedia && volume.Phase != domain.VolumeReady && !seenVolumes[volume.ID] {
			seenVolumes[volume.ID] = true
			items = append(items, recoveryItem{true, func(ctx context.Context) error { return r.media.ReconcileVolume(ctx, volume) }})
		}
	}
	for _, target := range targets.volumes {
		volume, err := r.store.ResolveVolume(ctx, target)
		if err != nil {
			return err
		}
		addVolume(volume)
	}
	for _, machine := range machines {
		volumes, err := r.store.ListMediaVolumesOwnedByMachine(ctx, machine.ID)
		if err != nil {
			return err
		}
		for _, volume := range volumes {
			addVolume(volume)
		}
	}
	for _, machine := range machines {
		items = append(items, recoveryItem{true, func(ctx context.Context) error { return r.recoverMachine(ctx, machine.ID) }})
	}
	// Without a global runtime-discovery pass, other network consumers may
	// still be uncertain. Validate selected anchors; never reclaim them here.
	if r.validateAnchor != nil {
		networks := append([]string(nil), targets.networks...)
		if targets.link != "" {
			network, err := r.linkNetwork(ctx, targets.link)
			if err != nil {
				return err
			}
			networks = append(networks, network.ID)
		}
		seenNetworks := map[string]bool{}
		for _, target := range networks {
			network, err := r.store.ResolveNetwork(ctx, target)
			if err != nil {
				return err
			}
			if seenNetworks[network.ID] {
				continue
			}
			seenNetworks[network.ID] = true
			items = append(items, recoveryItem{true, func(ctx context.Context) error { return r.validateAnchor(ctx, network.ID) }})
		}
	}
	return runRequestRecovery(ctx, items, r.timeout)
}

func runRequestRecovery(ctx context.Context, items []recoveryItem, timeout time.Duration) error {
	for _, selected := range []bool{false, true} {
		for _, item := range items {
			if item.selected != selected {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			attemptCtx, cancel := context.WithTimeout(ctx, timeout)
			err := item.run(attemptCtx)
			if err == nil {
				err = attemptCtx.Err()
			}
			cancel()
			if err == nil {
				continue
			}
			if selected {
				return err
			}
			// Unrelated failures are diagnostic-only; they must not become warnings
			// in the command's output. The background runner also records retries.
			logging.Debug(ctx, "unrelated resource reconciliation failed", "error", err)
		}
	}
	return ctx.Err()
}

func requestTargets(request any) recoveryTargets {
	switch q := request.(type) {
	case MachineTargetRequest:
		return recoveryTargets{machines: []string{q.Target}}
	case StartMachineRequest:
		return recoveryTargets{machines: []string{q.Target}}
	case RestartMachineRequest:
		return recoveryTargets{machines: []string{q.Target}, skipTargetRecovery: q.Force}
	case CloneMachineRequest:
		return recoveryTargets{machines: []string{q.Source}}
	case DestroyMachinesRequest:
		return recoveryTargets{machines: q.Targets, skipTargetRecovery: true}
	case HealthMachinesRequest:
		return recoveryTargets{machines: q.Targets}
	case UnpublishMachinePortRequest:
		return recoveryTargets{endpoint: q.Endpoint}
	case PublishMachinePortRequest:
		return recoveryTargets{machines: []string{q.Target}}
	case ListMachinePublicationsRequest:
		if q.Target != "" {
			return recoveryTargets{machines: []string{q.Target}}
		}
	case MachineShellRequest:
		return recoveryTargets{machines: []string{q.Target}}
	case CopyMachineFilesRequest:
		return recoveryTargets{machines: []string{q.Target}}
	case AttachMachineNetworkRequest:
		return recoveryTargets{machines: []string{q.Target}, networks: []string{q.Network}}
	case DetachMachineNetworkRequest:
		return recoveryTargets{machines: []string{q.Target}, networks: []string{q.Network}}
	case CaptureImageRequest:
		return recoveryTargets{machines: []string{q.Target}}
	case NetworkTargetRequest:
		return recoveryTargets{networks: []string{q.Target}}
	case NetworkLinkTargetRequest:
		return recoveryTargets{link: q.Target}
	case CreateNetworkLinkRequest:
		return recoveryTargets{networks: []string{q.Network}}
	case ReconcileNetworksRequest:
		if q.Machine != "" {
			return recoveryTargets{machines: []string{q.Machine}}
		}
	case VolumeTargetRequest:
		return recoveryTargets{volumes: []string{q.Target}}
	case RemoveVolumesRequest:
		return recoveryTargets{volumes: q.Targets}
	case StackUpRequest:
		return recoveryTargets{stack: q.Config.Name}
	case ApplyStackUpRequest:
		return recoveryTargets{stack: q.Plan.config.Name}
	case StackListRequest:
		return recoveryTargets{stack: q.Config.Name}
	case StackTargetRequest:
		return recoveryTargets{stack: q.Name}
	}
	return recoveryTargets{}
}

// Nested application calls share a pass; they must not recursively sweep the
// catalog while an outer operation owns resource claims.
func withRequestRecovery[Q, R any, F ~func(context.Context, Q) (R, error)](r requestRecovery, operation F) F {
	return withRequestRecoveryPolicy(r, operation, false)
}

// Observations retain local-mode recovery but never initiate daemon recovery.
func withRequestObservation[Q, R any, F ~func(context.Context, Q) (R, error)](r requestRecovery, operation F) F {
	return withRequestRecoveryPolicy(r, operation, r.daemonManaged)
}

func withRequestRecoveryPolicy[Q, R any, F ~func(context.Context, Q) (R, error)](r requestRecovery, operation F, skipTarget bool) F {
	if operation == nil {
		return nil
	}
	return func(ctx context.Context, request Q) (R, error) {
		if ctx.Value(requestRecoveryDone{}) == nil {
			targets := requestTargets(request)
			targets.skipTargetRecovery = targets.skipTargetRecovery || skipTarget
			if err := r.before(ctx, targets); err != nil {
				var zero R
				return zero, err
			}
			ctx = context.WithValue(ctx, requestRecoveryDone{}, true)
		}
		return operation(ctx, request)
	}
}
