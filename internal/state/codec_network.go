// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func listNetworks(ctx context.Context, r sqlRunner) ([]domain.Network, error) {
	rows, err := r.QueryContext(ctx, `SELECT id, name, bridge, mtu, namespace_pid, namespace_process_start_time, namespace_host_boot_id, created_at, stack, forward_lldp
FROM networks ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("query networks: %w", err)
	}
	var networks []domain.Network
	for rows.Next() {
		var network domain.Network
		var createdAt string
		if err := rows.Scan(&network.ID, &network.Name, &network.Bridge, &network.MTU, &network.NamespacePID,
			&network.NamespaceProcessStartTime, &network.NamespaceHostBootID, &createdAt, &network.Stack, &network.Options.ForwardLLDP); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network row: %w", err)), rows)
		}
		network.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network %q creation time: %w", network.Name, err)), rows)
		}
		networks = append(networks, network)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close network rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read networks: %w", err)
	}
	return networks, nil
}

func insertNetwork(ctx context.Context, r sqlRunner, network domain.Network) error {
	if err := rejectStackNetworkCreation(ctx, r, network); err != nil {
		return err
	}
	_, err := r.ExecContext(ctx, `INSERT INTO networks
	(id, name, bridge, mtu, namespace_pid, namespace_process_start_time, namespace_host_boot_id, created_at, stack, forward_lldp) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, network.ID,
		network.Name, network.Bridge, network.MTU, network.NamespacePID, network.NamespaceProcessStartTime,
		network.NamespaceHostBootID, formatTime(network.CreatedAt), network.Stack, network.Options.ForwardLLDP)
	return err
}

func listNetworkExports(ctx context.Context, r sqlRunner) ([]domain.NetworkExport, error) {
	rows, err := r.QueryContext(ctx, `SELECT id, network_id, host_interface,
network_interface, host_mac, mtu, desired_state, operation_state, created_at, updated_at
FROM network_exports ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("query network exports: %w", err)
	}
	var exports []domain.NetworkExport
	for rows.Next() {
		var export domain.NetworkExport
		var desired, operation, createdAt, updatedAt string
		if err := rows.Scan(&export.ID, &export.NetworkID, &export.HostInterface,
			&export.NetworkInterface, &export.HostMAC, &export.MTU, &desired, &operation,
			&createdAt, &updatedAt); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network export row: %w", err)), rows)
		}
		export.DesiredState = domain.ExportDesiredState(desired)
		export.OperationState = domain.ExportOperationState(operation)
		export.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network export creation time: %w", err)), rows)
		}
		export.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network export update time: %w", err)), rows)
		}
		exports = append(exports, export)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close network export rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read network exports: %w", err)
	}
	return exports, nil
}

func insertNetworkExport(ctx context.Context, r sqlRunner, export domain.NetworkExport) error {
	_, err := r.ExecContext(ctx, `INSERT INTO network_exports (
id, network_id, host_interface, network_interface, host_mac, mtu, desired_state,
operation_state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		export.ID, export.NetworkID, export.HostInterface, export.NetworkInterface,
		export.HostMAC, export.MTU, string(export.DesiredState), string(export.OperationState),
		formatTime(export.CreatedAt), formatTime(export.UpdatedAt))
	return err
}

func listNetworkLinks(ctx context.Context, r sqlRunner) ([]domain.NetworkLink, error) {
	rows, err := r.QueryContext(ctx, `SELECT id, network_id, external_interface, bridge,
mtu, owner_stack, desired_state, operation_state, created_at, updated_at
FROM network_links ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("query network links: %w", err)
	}
	var links []domain.NetworkLink
	for rows.Next() {
		var link domain.NetworkLink
		var desired, operation, createdAt, updatedAt string
		if err := rows.Scan(&link.ID, &link.NetworkID, &link.ExternalInterface,
			&link.Bridge, &link.MTU, &link.OwnerStack, &desired, &operation,
			&createdAt, &updatedAt); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network link row: %w", err)), rows)
		}
		link.DesiredState = domain.NetworkLinkDesiredState(desired)
		link.OperationState = domain.NetworkLinkOperationState(operation)
		link.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network link creation time: %w", err)), rows)
		}
		link.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode network link update time: %w", err)), rows)
		}
		links = append(links, link)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close network link rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read network links: %w", err)
	}
	return links, nil
}

func insertNetworkLink(ctx context.Context, r sqlRunner, link domain.NetworkLink) error {
	_, err := r.ExecContext(ctx, `INSERT INTO network_links (
id, network_id, external_interface, bridge, mtu, owner_stack, desired_state,
operation_state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		link.ID, link.NetworkID, link.ExternalInterface, link.Bridge, link.MTU,
		link.OwnerStack, string(link.DesiredState), string(link.OperationState),
		formatTime(link.CreatedAt), formatTime(link.UpdatedAt))
	return err
}
