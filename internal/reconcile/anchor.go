// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"strconv"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

// AnchorReconciler validates saved network namespace processes without
// adopting or signaling an ambiguous process.
type AnchorReconciler struct {
	Store *state.Store
	IP    toolip.Client
}

func (r AnchorReconciler) Reconcile(ctx context.Context) error {
	networks, err := r.Store.ListNetworks(ctx)
	if err != nil {
		return err
	}
	consumers, err := r.anchorConsumers(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, network := range networks {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if network.NamespacePID < 1 {
			continue
		}
		if err := r.reconcileAnchor(ctx, network, consumers[network.ID], false); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (r AnchorReconciler) reconcileAnchor(ctx context.Context, network domain.Network, consumed, validateOnly bool) error {
	observed, err := r.IP.ObserveNamespace(network.NamespacePID, network.ID)
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network namespace process could not be inspected during reconciliation",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Cause: err,
		}
	}
	if !observed.Alive {
		if validateOnly {
			return nil
		}
		var clearErr error
		saved := domain.ProcessIdentity{PID: network.NamespacePID, StartTime: network.NamespaceProcessStartTime, HostBootID: network.NamespaceHostBootID}
		if saved.Complete() {
			_, clearErr = r.Store.CompareAndClearNetworkNamespaceIdentity(ctx, network.ID, saved)
		} else {
			clearErr = r.Store.ClearNetworkNamespacePID(ctx, network.ID, network.NamespacePID)
		}
		if clearErr != nil {
			return &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "stale network namespace state could not be cleared",
				Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Cause: clearErr,
			}
		}
		return nil
	}
	if !observed.Owned {
		return anchorConflict(network, "the saved PID belongs to another process")
	}
	saved := domain.ProcessIdentity{PID: network.NamespacePID, StartTime: network.NamespaceProcessStartTime, HostBootID: network.NamespaceHostBootID}
	identity := domain.ProcessIdentity{PID: network.NamespacePID, StartTime: observed.ProcessStartTime, HostBootID: observed.HostBootID}
	if !identity.Complete() {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network namespace process identity is incomplete during reconciliation",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}},
			Hint:   "inspect the saved network namespace before retrying",
		}
	}
	if saved.Complete() && identity.Complete() && saved != identity {
		return anchorConflict(network, "the saved PID was reused by another network anchor")
	}
	if validateOnly {
		return nil
	}
	if !saved.Complete() && identity.Complete() {
		updated, err := r.Store.CompareAndSwapNetworkNamespacePID(ctx, network.ID, network.NamespacePID, network.NamespacePID, identity)
		if err != nil {
			return &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "network namespace process identity could not be saved during reconciliation",
				Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Cause: err,
			}
		}
		if !updated {
			return nil
		}
	}
	if consumed {
		return nil
	}
	if err := r.IP.StopNamespace(ctx, network.NamespacePID); err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "unused network namespace process could not be stopped during reconciliation",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Cause: err,
		}
	}
	if _, err := r.Store.CompareAndClearNetworkNamespaceIdentity(ctx, network.ID, identity); err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "unused network namespace state could not be cleared during reconciliation",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Cause: err,
		}
	}
	return nil
}

func (r AnchorReconciler) anchorConsumers(ctx context.Context) (map[string]bool, error) {
	consumers := make(map[string]bool)
	machines, err := r.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, machine := range machines {
		// Saved stopped state is not proof of process absence. Keep configured
		// dependencies while the machine exists, including missing-runtime orphans.
		for _, nic := range machine.NICs {
			consumers[nic.NetworkID] = true
		}
		if machine.Runtime != nil {
			for _, nic := range machine.Runtime.NICs {
				consumers[nic.NetworkID] = true
			}
		}
	}
	pairs, err := r.Store.ListNetworkPairs(ctx)
	if err != nil {
		return nil, err
	}
	for _, pair := range pairs {
		if pair.LocalNetworkID == "" || pair.NamespacePID < 1 {
			continue
		}
		observation, observeErr := r.IP.ObserveNamespace(pair.NamespacePID, "")
		if observeErr != nil {
			return nil, observeErr
		}
		if observation.Alive {
			consumers[pair.LocalNetworkID] = true
		}
	}
	exports, err := r.Store.ListNetworkExports(ctx)
	if err != nil {
		return nil, err
	}
	for _, export := range exports {
		if export.DesiredState == domain.ExportVisible || export.OperationState == domain.ExportApplying {
			consumers[export.NetworkID] = true
		}
	}
	return consumers, nil
}

func anchorConflict(network domain.Network, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network namespace process identity does not match saved state",
		Fields: []diagnostic.Field{
			{Label: "network", Value: network.Name},
			{Label: "saved PID", Value: strconv.Itoa(network.NamespacePID)},
			{Label: "reason", Value: reason},
		},
		Hint: "inspect the saved network namespace before retrying",
	}
}

// ReconcileNetwork validates one saved anchor without reconciling other networks.
func (r AnchorReconciler) ReconcileNetwork(ctx context.Context, id string) error {
	network, err := r.Store.ResolveNetwork(ctx, id)
	if err != nil {
		return err
	}
	if network.NamespacePID < 1 {
		return nil
	}
	consumers, err := r.anchorConsumers(ctx)
	if err != nil {
		return err
	}
	return r.reconcileAnchor(ctx, network, consumers[network.ID], false)
}

// ValidateNetwork checks saved anchor identity without changing state or stopping
// processes. It remains safe when machine recovery leaves consumers uncertain.
func (r AnchorReconciler) ValidateNetwork(ctx context.Context, id string) error {
	network, err := r.Store.ResolveNetwork(ctx, id)
	if err != nil {
		return err
	}
	if network.NamespacePID < 1 {
		return nil
	}
	return r.reconcileAnchor(ctx, network, true, true)
}
