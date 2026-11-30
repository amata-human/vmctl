// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/macaddr"
)

type ExportRuntime struct {
	*namespaceRuntime
}

func NewExport(network domain.Network, id string, now time.Time) domain.NetworkExport {
	return domain.NetworkExport{
		ID: id, NetworkID: network.ID,
		HostInterface: interfaceName("vmx", id), NetworkInterface: interfaceName("vme", id),
		HostMAC: macaddr.ForID("network-export\x00" + id), MTU: network.MTU,
		DesiredState: domain.ExportHidden, OperationState: domain.ExportApplying,
		CreatedAt: now.UTC(), UpdatedAt: now.UTC(),
	}
}

func (m *ExportRuntime) Observe(ctx context.Context, network domain.Network, export domain.NetworkExport) (domain.ExportRuntimeState, error) {
	state, _, _, err := m.observeExport(ctx, network, export)
	return state, err
}

func (m *ExportRuntime) observeExport(ctx context.Context, network domain.Network, export domain.NetworkExport) (domain.ExportRuntimeState, bool, bool, error) {
	anchor, available, err := m.exportNamespace(ctx, network)
	if err != nil {
		return "", false, false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network export namespace could not be resolved", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "stage", Value: "inspect network namespace"}}, Cause: err}
	}
	if !available {
		return domain.ExportRuntimeAbsent, false, false, nil
	}
	observed, err := m.ipClient().ObserveExport(ctx, anchor, ipExport(network, export))
	if err != nil {
		return "", false, false, err
	}
	switch observed.State {
	case toolip.ExportPresent:
		return domain.ExportRuntimePresent, observed.InspectionLimited, observed.Owned, nil
	case toolip.ExportAttached:
		return domain.ExportRuntimeAttached, observed.InspectionLimited, observed.Owned, nil
	case toolip.ExportConflict:
		return domain.ExportRuntimeConflict, observed.InspectionLimited, false, nil
	case toolip.ExportPartial:
		return domain.ExportRuntimePartial, observed.InspectionLimited, observed.Owned, nil
	default:
		return domain.ExportRuntimeAbsent, observed.InspectionLimited, false, nil
	}
}

func (m *ExportRuntime) Publish(ctx context.Context, network domain.Network, export domain.NetworkExport) (returnErr error) {
	published := false
	observed, _, owned, err := m.observeExport(ctx, network, export)
	if err != nil {
		return err
	}
	switch observed {
	case domain.ExportRuntimePresent, domain.ExportRuntimeAttached:
		return nil
	case domain.ExportRuntimeConflict:
		return exportConflict(network, export)
	case domain.ExportRuntimePartial:
		if !owned {
			return partialExport(network, export)
		}
		if err := m.ipClient().HideExport(ctx, export.HostInterface); err != nil {
			return publishError(network.Name, "remove incomplete owned host veth", err)
		}
	}
	anchor, ok, err := m.exportNamespace(ctx, network)
	if err != nil {
		return publishError(network.Name, "locate isolated network namespace", err)
	}
	if !ok {
		var holder int
		var namespaceErr error
		anchor, holder, namespaceErr = m.networkNamespace(ctx, network)
		if namespaceErr != nil {
			return publishError(network.Name, "start isolated network namespace", namespaceErr)
		}
		if holder > 0 {
			defer func() {
				if published {
					return
				}
				if cleanupErr := m.releaseUnusedNetworkNamespace(context.WithoutCancel(ctx), network.ID, export.ID); cleanupErr != nil {
					cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "unused network namespace could not be released", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "recovery", Value: "an isolated namespace may remain"}}, Hint: "inspect network runtime state before retrying", Cause: cleanupErr}
					if returnErr == nil {
						returnErr = cleanup
					} else {
						returnErr = diagnostic.WithRelated(returnErr, cleanup)
					}
				}
			}()
		}
		if err := m.ensureBridge(ctx, anchor, network); err != nil {
			return publishError(network.Name, "prepare network bridge", err)
		}
		anchor, ok, err = m.exportNamespace(ctx, network)
		if err != nil {
			return publishError(network.Name, "locate isolated network namespace", err)
		}
		if !ok {
			return publishError(network.Name, "locate isolated network namespace", errors.New("network namespace is unavailable"))
		}
	}
	if err := m.ipClient().PublishExport(ctx, anchor, ipExport(network, export)); err != nil {
		return publishError(network.Name, "publish host veth", err)
	}
	published = true
	return nil
}

func (m *ExportRuntime) Hide(ctx context.Context, network domain.Network, export domain.NetworkExport) error {
	observed, inspectionLimited, _, err := m.observeExport(ctx, network, export)
	if err != nil {
		return err
	}
	if observed == domain.ExportRuntimeAbsent && inspectionLimited {
		_, namespaceExists, namespaceErr := m.exportNamespace(ctx, network)
		if namespaceErr != nil {
			return namespaceErr
		}
		if namespaceExists {
			return &HostPrivilegeError{Network: network.Name, Operation: "inspect VM-side veth", Capability: "CAP_SYS_ADMIN", Err: syscall.EPERM}
		}
	}
	switch observed {
	case domain.ExportRuntimeAbsent:
		return m.releaseUnusedNetworkNamespace(ctx, network.ID, export.ID)
	case domain.ExportRuntimeAttached:
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network export is still in use", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "consumer interface", Value: export.NetworkInterface}}, Hint: "detach the live consumer before hiding the network"}
	case domain.ExportRuntimeConflict:
		return exportConflict(network, export)
	case domain.ExportRuntimePartial:
		return partialExport(network, export)
	}
	if err := m.ipClient().HideExport(ctx, export.HostInterface); err != nil {
		return publishError(network.Name, "withdraw host veth", err)
	}
	return m.releaseUnusedNetworkNamespace(ctx, network.ID, export.ID)
}

func exportAlias(id string) string { return "vm-export:" + id }

func ipExport(network domain.Network, export domain.NetworkExport) toolip.Export {
	return toolip.Export{
		HostInterface: export.HostInterface, NetworkInterface: export.NetworkInterface,
		HostMAC: export.HostMAC, Bridge: network.Bridge, Alias: exportAlias(export.ID), MTU: export.MTU,
	}
}

func (m *ExportRuntime) exportNamespace(ctx context.Context, network domain.Network) (int, bool, error) {
	current, err := m.Store.ResolveNetwork(ctx, network.ID)
	if err != nil {
		return 0, false, err
	}
	if current.NamespacePID < 1 {
		return 0, false, nil
	}
	observation, err := m.ipClient().ObserveNamespace(current.NamespacePID, current.ID)
	if err != nil {
		return 0, false, err
	}
	if observation.Alive && observation.Owned {
		if err := validateNetworkProcessIdentity(current, observation); err != nil {
			return 0, false, err
		}
	}
	return current.NamespacePID, observation.Alive && observation.Owned, nil
}

func (m *ExportRuntime) releaseUnusedNetworkNamespace(ctx context.Context, networkID, excludedExport string) error {
	retain, err := m.networkRuntimeInUse(ctx, networkID, "", "", excludedExport)
	if err != nil || retain {
		return err
	}
	network, err := m.Store.ResolveNetwork(ctx, networkID)
	if err != nil {
		return err
	}
	observation, err := m.ipClient().ObserveNamespace(network.NamespacePID, network.ID)
	if err != nil {
		return err
	}
	if network.NamespacePID < 1 || !observation.Alive || !observation.Owned {
		return nil
	}
	if err := validateNetworkProcessIdentity(network, observation); err != nil {
		return err
	}
	if err := m.ipClient().StopNamespace(ctx, network.NamespacePID); err != nil {
		return err
	}
	return m.Store.ClearNetworkNamespacePID(ctx, network.ID, network.NamespacePID)
}

func publishError(network, operation string, err error) error {
	if isPermissionError(err) {
		return &HostPrivilegeError{Network: network, Operation: operation, Err: syscall.EPERM}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network export failed", Fields: []diagnostic.Field{{Label: "network", Value: network}, {Label: "stage", Value: operation}}, Cause: err}
}

func exportConflict(network domain.Network, export domain.NetworkExport) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network export conflicts with an existing host interface", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "host interface", Value: export.HostInterface}}, Hint: "inspect the existing interface before retrying"}
}

func partialExport(network domain.Network, export domain.NetworkExport) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network export is partially configured", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "host interface", Value: export.HostInterface}, {Label: "VM interface", Value: export.NetworkInterface}}, Hint: fmt.Sprintf("run 'vm network inspect %s' to inspect its runtime state", network.Name)}
}

func isPermissionError(err error) bool {
	detail := err.Error()
	var captured interface{ DebugOutput() string }
	if errors.As(err, &captured) {
		detail += "\n" + captured.DebugOutput()
	}
	lower := strings.ToLower(detail)
	return errors.Is(err, syscall.EPERM) || strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "permission denied")
}
