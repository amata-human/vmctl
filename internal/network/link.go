// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type LinkRuntime struct {
	IP toolip.Client
}

func NewNetworkLink(network domain.Network, id, externalInterface string, now time.Time) domain.NetworkLink {
	return domain.NetworkLink{
		ID: id, NetworkID: network.ID, ExternalInterface: externalInterface,
		Bridge: interfaceName("vml", id), MTU: network.MTU,
		DesiredState: domain.NetworkLinkPresent, OperationState: domain.NetworkLinkApplying,
		CreatedAt: now.UTC(), UpdatedAt: now.UTC(),
	}
}

func (m *LinkRuntime) Observe(ctx context.Context, network domain.Network, export domain.NetworkExport, link domain.NetworkLink) (domain.NetworkLinkRuntimeState, error) {
	if m == nil || m.IP == nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network links are not supported by this VM backend"}
	}
	observed, err := m.IP.ObserveHostNetworkLink(ctx, ipHostNetworkLink(network, export, link))
	if err != nil {
		return "", linkProviderError(network, link, "inspect host network link", err)
	}
	return domainLinkRuntimeState(observed.State), nil
}

func (m *LinkRuntime) Preflight(ctx context.Context, network domain.Network, export domain.NetworkExport, link domain.NetworkLink) error {
	if m == nil || m.IP == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network links are not supported by this VM backend"}
	}
	observed, err := m.IP.ObserveHostNetworkLink(ctx, ipHostNetworkLink(network, export, link))
	if err != nil {
		return linkProviderError(network, link, "inspect host network link", err)
	}
	switch observed.State {
	case toolip.HostNetworkLinkTargetMissing:
		return &diagnostic.Error{
			Code: diagnostic.CodeNotFound, Summary: "network link interface is absent",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "expected interface", Value: link.ExternalInterface}},
			Hint:   "create the interface in this network namespace and retry stack up",
		}
	case toolip.HostNetworkLinkConflict:
		return linkConflict(network, link, observed.Detail)
	default:
		return nil
	}
}

func (m *LinkRuntime) Ensure(ctx context.Context, network domain.Network, export domain.NetworkExport, link domain.NetworkLink) error {
	if m == nil || m.IP == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network links are not supported by this VM backend"}
	}
	observed, err := m.IP.ObserveHostNetworkLink(ctx, ipHostNetworkLink(network, export, link))
	if err != nil {
		return linkProviderError(network, link, "inspect host network link", err)
	}
	if observed.State == toolip.HostNetworkLinkTargetMissing {
		return &diagnostic.Error{
			Code: diagnostic.CodeNotFound, Summary: "network link interface is absent",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "expected interface", Value: link.ExternalInterface}},
			Hint:   "create the interface in this network namespace and retry the command",
		}
	}
	if observed.State == toolip.HostNetworkLinkConflict {
		return linkConflict(network, link, observed.Detail)
	}
	if err := m.IP.EnsureHostNetworkLink(ctx, ipHostNetworkLink(network, export, link)); err != nil {
		return linkProviderError(network, link, "configure host network link", err)
	}
	return nil
}

func (m *LinkRuntime) Remove(ctx context.Context, network domain.Network, export domain.NetworkExport, link domain.NetworkLink) error {
	if m == nil || m.IP == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network links are not supported by this VM backend"}
	}
	if err := m.IP.RemoveHostNetworkLink(ctx, ipHostNetworkLink(network, export, link)); err != nil {
		return linkProviderError(network, link, "remove host network link", err)
	}
	return nil
}

func networkLinkAlias(id string) string { return "vm-network-link:" + id }

func ipHostNetworkLink(network domain.Network, export domain.NetworkExport, link domain.NetworkLink) toolip.HostNetworkLink {
	return toolip.HostNetworkLink{
		Bridge: link.Bridge, Alias: networkLinkAlias(link.ID),
		ExternalInterface: link.ExternalInterface, ExportInterface: export.HostInterface,
		ExportAlias: exportAlias(export.ID), MTU: link.MTU,
		GroupForwardMask: groupForwardMask(network.Options),
	}
}

func domainLinkRuntimeState(state toolip.HostNetworkLinkState) domain.NetworkLinkRuntimeState {
	switch state {
	case toolip.HostNetworkLinkReady:
		return domain.NetworkLinkRuntimeReady
	case toolip.HostNetworkLinkTargetMissing:
		return domain.NetworkLinkRuntimeTargetMissing
	case toolip.HostNetworkLinkPartial:
		return domain.NetworkLinkRuntimePartial
	case toolip.HostNetworkLinkConflict:
		return domain.NetworkLinkRuntimeConflict
	default:
		return domain.NetworkLinkRuntimeAbsent
	}
}

func linkProviderError(network domain.Network, link domain.NetworkLink, operation string, err error) error {
	if isPermissionError(err) {
		return &HostPrivilegeError{Network: network.Name, Operation: operation, Err: err}
	}
	var conflict *toolip.HostNetworkLinkConflictError
	if errors.As(err, &conflict) {
		return linkConflict(network, link, conflict.Detail)
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "network link operation failed",
		Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "external interface", Value: link.ExternalInterface}, {Label: "stage", Value: operation}},
		Cause:  err,
	}
}

func linkConflict(network domain.Network, link domain.NetworkLink, detail string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network link conflicts with existing host state",
		Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "external interface", Value: link.ExternalInterface}, {Label: "conflict", Value: detail}},
		Hint:   fmt.Sprintf("correct the host interface state and run 'vm network link reconcile %s'", network.Name),
	}
}
