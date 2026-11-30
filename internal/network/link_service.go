// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

type LinkStore interface {
	ExportStore
	ListNetworkLinks(context.Context) ([]domain.NetworkLink, error)
	NetworkLink(context.Context, string) (domain.NetworkLink, error)
	AddNetworkLink(context.Context, domain.NetworkLink) error
	UpdateNetworkLink(context.Context, domain.NetworkLink) error
	RemoveNetworkLink(context.Context, string) error
	ResolveNetwork(context.Context, string) (domain.Network, error)
}

type LinkService struct {
	Store   LinkStore
	Runtime LinkManager
	Exports ExportService
	NewID   func() (string, error)
	Now     func() time.Time
}

type LinkResult struct {
	Network  domain.Network
	Link     domain.NetworkLink
	Export   *domain.NetworkExport
	Observed domain.NetworkLinkRuntimeState
}

func NewLinkService(store LinkStore, runtime LinkManager, exports ExportService) LinkService {
	return LinkService{Store: store, Runtime: runtime, Exports: exports, NewID: identifier.New, Now: time.Now}
}

func (s LinkService) Create(ctx context.Context, network domain.Network, externalInterface string) (LinkResult, error) {
	return s.create(ctx, network, externalInterface, "")
}

func (s LinkService) CreateOwned(ctx context.Context, network domain.Network, externalInterface, ownerStack string) (LinkResult, error) {
	if strings.TrimSpace(ownerStack) == "" {
		return LinkResult{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network link stack owner is required"}
	}
	return s.create(ctx, network, externalInterface, ownerStack)
}

func (s LinkService) create(ctx context.Context, network domain.Network, externalInterface, ownerStack string) (LinkResult, error) {
	if err := s.validate(network); err != nil {
		return LinkResult{}, err
	}
	if err := validateNetworkLinkInterface(externalInterface); err != nil {
		return LinkResult{}, err
	}
	links, err := s.Store.ListNetworkLinks(ctx)
	if err != nil {
		return LinkResult{}, err
	}
	for _, current := range links {
		switch {
		case current.NetworkID == network.ID && current.ExternalInterface == externalInterface:
			if current.OwnerStack != ownerStack {
				return LinkResult{}, networkLinkOwnershipError(network, current, ownerStack)
			}
			if ownerStack != "" && current.DesiredState == domain.NetworkLinkAbsent {
				return LinkResult{}, stackNetworkLinkRemovalInProgress(network, current)
			}
			return s.reconcileSaved(ctx, network, current)
		case current.NetworkID == network.ID:
			return LinkResult{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network already has a managed link", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "saved interface", Value: current.ExternalInterface}, {Label: "requested interface", Value: externalInterface}}, Hint: fmt.Sprintf("remove the existing link before connecting %s", externalInterface)}
		case current.ExternalInterface == externalInterface:
			return LinkResult{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "external interface is already used by a managed link", Fields: []diagnostic.Field{{Label: "external interface", Value: externalInterface}}, Hint: "inspect the existing network link before retrying"}
		}
	}
	if existing, err := s.Store.NetworkExport(ctx, network.ID); err == nil {
		if existing.DesiredState != domain.ExportHidden || existing.OperationState != domain.ExportReady {
			return LinkResult{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network already has an imperative export", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Hint: fmt.Sprintf("run 'vm network unexport %s' before creating a managed link", network.Name)}
		}
		if _, err := s.Exports.Unexport(ctx, network); err != nil {
			return LinkResult{}, err
		}
		if err := s.Store.RemoveNetworkExport(ctx, existing.ID); err != nil {
			return LinkResult{}, err
		}
	} else if !errors.Is(err, identifier.ErrNotFound) {
		return LinkResult{}, err
	}
	newID := s.NewID
	if newID == nil {
		newID = identifier.New
	}
	id, err := newID()
	if err != nil {
		return LinkResult{}, err
	}
	link := NewNetworkLink(network, id, externalInterface, s.now())
	link.OwnerStack = ownerStack
	if err := s.Store.AddNetworkLink(ctx, link); err != nil {
		return LinkResult{}, err
	}
	result, err := s.reconcileSaved(ctx, network, link)
	if err == nil {
		return result, nil
	}
	if cleanupErr := s.rollbackCreate(context.WithoutCancel(ctx), network, link); cleanupErr != nil {
		return LinkResult{}, diagnostic.WithRelated(err, cleanupErr)
	}
	return LinkResult{}, err
}

// Preflight verifies durable ownership and the external target without
// changing saved state or host networking. It deliberately accepts absent or
// partial owned runtime because CreateOwned can converge those states later.
func (s LinkService) Preflight(ctx context.Context, network domain.Network, externalInterface, ownerStack string) error {
	if err := s.validate(network); err != nil {
		return err
	}
	if strings.TrimSpace(ownerStack) == "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network link stack owner is required"}
	}
	if err := validateNetworkLinkInterface(externalInterface); err != nil {
		return err
	}
	links, err := s.Store.ListNetworkLinks(ctx)
	if err != nil {
		return err
	}
	var saved *domain.NetworkLink
	for index := range links {
		current := links[index]
		switch {
		case current.NetworkID == network.ID && current.ExternalInterface == externalInterface:
			if current.OwnerStack != ownerStack {
				return networkLinkOwnershipError(network, current, ownerStack)
			}
			if current.DesiredState == domain.NetworkLinkAbsent {
				return stackNetworkLinkRemovalInProgress(network, current)
			}
			copy := current
			saved = &copy
		case current.NetworkID == network.ID:
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack network link configuration changed", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "saved interface", Value: current.ExternalInterface}, {Label: "requested interface", Value: externalInterface}}, Hint: "run 'vm stack down' before changing the network link"}
		case current.ExternalInterface == externalInterface:
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "external interface is already used by a managed link", Fields: []diagnostic.Field{{Label: "external interface", Value: externalInterface}}, Hint: "inspect the existing network link before retrying"}
		}
	}
	if saved == nil {
		if existing, exportErr := s.Store.NetworkExport(ctx, network.ID); exportErr == nil && existing.DesiredState == domain.ExportVisible {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network already has an imperative export", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Hint: fmt.Sprintf("run 'vm network unexport %s' before applying the stack", network.Name)}
		} else if exportErr != nil && !errors.Is(exportErr, identifier.ErrNotFound) {
			return exportErr
		}
	}
	link := NewNetworkLink(network, "preflight", externalInterface, s.now())
	export := NewExport(network, "preflight", s.now())
	if saved != nil {
		link = *saved
		if current, exportErr := s.Store.NetworkExport(ctx, network.ID); exportErr == nil {
			export = current
		} else if !errors.Is(exportErr, identifier.ErrNotFound) {
			return exportErr
		}
	}
	if preflight, ok := s.Runtime.(LinkPreflighter); ok {
		return preflight.Preflight(ctx, network, export, link)
	}
	observed, err := s.Runtime.Observe(ctx, network, export, link)
	if err != nil {
		return err
	}
	switch observed {
	case domain.NetworkLinkRuntimeTargetMissing:
		return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "network link interface is absent", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "expected interface", Value: externalInterface}}, Hint: "create the interface in this network namespace and retry stack up"}
	case domain.NetworkLinkRuntimeConflict:
		return linkConflict(network, link, "external interface or owned link state is incompatible")
	default:
		return nil
	}
}

func (s LinkService) List(ctx context.Context) ([]LinkResult, error) {
	links, err := s.Store.ListNetworkLinks(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]LinkResult, 0, len(links))
	for _, link := range links {
		network, err := s.Store.ResolveNetwork(ctx, link.NetworkID)
		if err != nil {
			return nil, err
		}
		result, err := s.observe(ctx, network, link)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

func (s LinkService) Inspect(ctx context.Context, target string) (LinkResult, error) {
	network, link, err := s.resolve(ctx, target)
	if err != nil {
		return LinkResult{}, err
	}
	return s.observe(ctx, network, link)
}

func (s LinkService) Reconcile(ctx context.Context, target string) (LinkResult, error) {
	network, link, err := s.resolve(ctx, target)
	if err != nil {
		return LinkResult{}, err
	}
	return s.reconcileSaved(ctx, network, link)
}

func (s LinkService) Remove(ctx context.Context, target string) (LinkResult, error) {
	network, link, err := s.resolve(ctx, target)
	if err != nil {
		return LinkResult{}, err
	}
	if link.OwnerStack != "" {
		return LinkResult{}, managedNetworkLinkError(network, link)
	}
	return s.removeResolved(ctx, network, link)
}

func (s LinkService) RemoveOwned(ctx context.Context, target, ownerStack string) (LinkResult, error) {
	network, link, err := s.resolve(ctx, target)
	if err != nil {
		return LinkResult{}, err
	}
	if link.OwnerStack != ownerStack || strings.TrimSpace(ownerStack) == "" {
		return LinkResult{}, networkLinkOwnershipError(network, link, ownerStack)
	}
	return s.removeResolved(ctx, network, link)
}

func (s LinkService) removeResolved(ctx context.Context, network domain.Network, link domain.NetworkLink) (LinkResult, error) {
	link.DesiredState = domain.NetworkLinkAbsent
	link.OperationState = domain.NetworkLinkApplying
	link.UpdatedAt = s.now()
	if err := s.Store.UpdateNetworkLink(ctx, link); err != nil {
		return LinkResult{}, err
	}
	result := LinkResult{Network: network, Link: link}
	export, exportErr := s.Store.NetworkExport(ctx, network.ID)
	if exportErr == nil {
		result.Export = &export
		if err := s.Runtime.Remove(ctx, network, export, link); err != nil {
			return result, err
		}
		if _, err := s.Exports.Unexport(ctx, network); err != nil {
			return result, err
		}
		if err := s.Store.RemoveNetworkExport(ctx, export.ID); err != nil {
			return result, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "network link runtime was removed but its export state remains", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Hint: fmt.Sprintf("run 'vm network link reconcile %s' to finish removal", network.Name), Cause: err}
		}
	} else if !errors.Is(exportErr, identifier.ErrNotFound) {
		return result, exportErr
	}
	if err := s.Store.RemoveNetworkLink(ctx, link.ID); err != nil {
		return result, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "network link runtime was removed but its saved intent remains", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Hint: fmt.Sprintf("run 'vm network link reconcile %s' to finish removal", network.Name), Cause: err}
	}
	result.Observed = domain.NetworkLinkRuntimeAbsent
	return result, nil
}

func (s LinkService) reconcileSaved(ctx context.Context, network domain.Network, link domain.NetworkLink) (LinkResult, error) {
	if link.DesiredState == domain.NetworkLinkAbsent {
		return s.removeResolved(ctx, network, link)
	}
	link.OperationState = domain.NetworkLinkApplying
	link.UpdatedAt = s.now()
	if err := s.Store.UpdateNetworkLink(ctx, link); err != nil {
		return LinkResult{}, err
	}
	exportResult, err := s.Exports.Export(ctx, network)
	if err != nil {
		return LinkResult{Network: network, Link: link}, err
	}
	if err := s.Runtime.Ensure(ctx, network, exportResult.Export, link); err != nil {
		return LinkResult{Network: network, Link: link, Export: &exportResult.Export}, err
	}
	link.OperationState = domain.NetworkLinkReady
	link.UpdatedAt = s.now()
	if err := s.Store.UpdateNetworkLink(ctx, link); err != nil {
		return LinkResult{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "network link was configured but its saved state could not be updated", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "external interface", Value: link.ExternalInterface}}, Hint: fmt.Sprintf("run 'vm network link reconcile %s' before retrying", network.Name), Cause: err}
	}
	observed, err := s.Runtime.Observe(ctx, network, exportResult.Export, link)
	return LinkResult{Network: network, Link: link, Export: &exportResult.Export, Observed: observed}, err
}

func (s LinkService) observe(ctx context.Context, network domain.Network, link domain.NetworkLink) (LinkResult, error) {
	result := LinkResult{Network: network, Link: link, Observed: domain.NetworkLinkRuntimePartial}
	export, err := s.Store.NetworkExport(ctx, network.ID)
	if errors.Is(err, identifier.ErrNotFound) {
		return result, nil
	}
	if err != nil {
		return LinkResult{}, err
	}
	result.Export = &export
	result.Observed, err = s.Runtime.Observe(ctx, network, export, link)
	return result, err
}

func (s LinkService) resolve(ctx context.Context, target string) (domain.Network, domain.NetworkLink, error) {
	links, err := s.Store.ListNetworkLinks(ctx)
	if err != nil {
		return domain.Network{}, domain.NetworkLink{}, err
	}
	type match struct {
		network domain.Network
		link    domain.NetworkLink
	}
	var exact, prefix []match
	seenExact, seenPrefix := make(map[string]bool), make(map[string]bool)
	lowerTarget := strings.ToLower(target)
	for _, link := range links {
		network, resolveErr := s.Store.ResolveNetwork(ctx, link.NetworkID)
		if resolveErr != nil {
			return domain.Network{}, domain.NetworkLink{}, resolveErr
		}
		candidate := match{network: network, link: link}
		if strings.EqualFold(link.ID, target) || strings.EqualFold(network.ID, target) || network.Name == target {
			if !seenExact[link.ID] {
				exact = append(exact, candidate)
				seenExact[link.ID] = true
			}
			continue
		}
		if target != "" && (strings.HasPrefix(strings.ToLower(link.ID), lowerTarget) || strings.HasPrefix(strings.ToLower(network.ID), lowerTarget)) && !seenPrefix[link.ID] {
			prefix = append(prefix, candidate)
			seenPrefix[link.ID] = true
		}
	}
	matches := exact
	if len(matches) == 0 {
		matches = prefix
	}
	if len(matches) == 1 {
		return matches[0].network, matches[0].link, nil
	}
	if len(matches) > 1 {
		lines := make([]string, 0, len(matches))
		for _, candidate := range matches {
			lines = append(lines, fmt.Sprintf("%s  %s", candidate.link.ID, candidate.network.Name))
		}
		return domain.Network{}, domain.NetworkLink{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network link target is ambiguous", Fields: []diagnostic.Field{{Label: "target", Value: target}, {Label: "matching links", Lines: lines}}, Hint: "retry with a complete network link ID", Cause: identifier.ErrAmbiguous}
	}
	return domain.Network{}, domain.NetworkLink{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "network link was not found", Fields: []diagnostic.Field{{Label: "target", Value: target}}, Hint: "run 'vm network link list' to list managed links", Cause: identifier.ErrNotFound}
}

func (s LinkService) rollbackCreate(ctx context.Context, network domain.Network, link domain.NetworkLink) error {
	var cleanup []error
	export, err := s.Store.NetworkExport(ctx, network.ID)
	if err == nil {
		if removeErr := s.Runtime.Remove(ctx, network, export, link); removeErr != nil {
			cleanup = append(cleanup, removeErr)
		} else {
			if _, unexportErr := s.Exports.Unexport(ctx, network); unexportErr != nil {
				cleanup = append(cleanup, unexportErr)
			} else if stateErr := s.Store.RemoveNetworkExport(ctx, export.ID); stateErr != nil {
				cleanup = append(cleanup, stateErr)
			}
		}
	} else if !errors.Is(err, identifier.ErrNotFound) {
		cleanup = append(cleanup, err)
	}
	if len(cleanup) != 0 {
		return errors.Join(cleanup...)
	}
	if err := s.Store.RemoveNetworkLink(ctx, link.ID); err != nil && !errors.Is(err, identifier.ErrNotFound) {
		cleanup = append(cleanup, err)
	}
	return errors.Join(cleanup...)
}

func (s LinkService) validate(network domain.Network) error {
	if s.Store == nil || s.Runtime == nil || s.Exports.Store == nil || s.Exports.Runtime == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network link operation is unavailable"}
	}
	if network.ID == "" || network.Name == "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network identity is incomplete"}
	}
	return nil
}

func (s LinkService) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

func validateNetworkLinkInterface(externalInterface string) error {
	if externalInterface == "" || strings.TrimSpace(externalInterface) != externalInterface || len(externalInterface) > 15 {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network link interface name is invalid", Fields: []diagnostic.Field{{Label: "received interface", Value: externalInterface}, {Label: "expected value", Value: "an existing Linux interface name of 1–15 characters"}}}
	}
	return nil
}

func networkLinkOwnershipError(network domain.Network, link domain.NetworkLink, requestedOwner string) error {
	savedOwner := link.OwnerStack
	if savedOwner == "" {
		savedOwner = "imperative"
	}
	requested := requestedOwner
	if requested == "" {
		requested = "imperative"
	}
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network link is owned by another workflow", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "saved owner", Value: savedOwner}, {Label: "requested owner", Value: requested}}, Hint: "remove the existing link with its owning workflow before retrying"}
}

func managedNetworkLinkError(network domain.Network, link domain.NetworkLink) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network link is managed by a stack", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "stack", Value: link.OwnerStack}}, Hint: fmt.Sprintf("use 'vm stack rm %q' to destroy the owning stack", link.OwnerStack)}
}

func stackNetworkLinkRemovalInProgress(network domain.Network, link domain.NetworkLink) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack network link removal is incomplete", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "external interface", Value: link.ExternalInterface}, {Label: "stack", Value: link.OwnerStack}}, Hint: "retry 'vm stack down' before applying the stack again"}
}

// ResolveNetwork resolves a link's owning network without observing its runtime.
func (s LinkService) ResolveNetwork(ctx context.Context, target string) (domain.Network, error) {
	network, _, err := s.resolve(ctx, target)
	return network, err
}
