// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func (s *Store) AddNetwork(ctx context.Context, network domain.Network) error {
	return s.write(ctx, "add network state", func(conn *sql.Conn) error {
		networks, err := listNetworks(ctx, conn)
		if err != nil {
			return err
		}
		for _, existing := range networks {
			if existing.Name == network.Name {
				return &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "network name is already in use",
					Fields: []diagnostic.Field{
						{Label: "requested name", Value: network.Name},
						{Label: "existing network", Value: fmt.Sprintf("%s (%s)", existing.Name, shortReference(existing.ID))},
					},
					Hint: "choose a different network name", Cause: ErrNetworkExists,
				}
			}
		}
		if err := insertNetwork(ctx, conn, network); err != nil {
			return fmt.Errorf("add network %q: %w", network.Name, err)
		}
		return nil
	})
}

func (s *Store) EnsureDefaultNetwork(ctx context.Context, network domain.Network) (domain.Network, error) {
	var result domain.Network
	err := s.write(ctx, "ensure default network state", func(conn *sql.Conn) error {
		networks, err := listNetworks(ctx, conn)
		if err != nil {
			return err
		}
		for _, existing := range networks {
			if existing.Name == "default" {
				result = existing
				return nil
			}
		}
		if err := insertNetwork(ctx, conn, network); err != nil {
			return fmt.Errorf("add default network: %w", err)
		}
		result = network
		return nil
	})
	return result, err
}

func (s *Store) ListNetworks(ctx context.Context) ([]domain.Network, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Network, error) { return listNetworks(ctx, r) })
}

func (s *Store) CompareAndSwapNetworkNamespacePID(ctx context.Context, id string, expected, desired int, identity ...domain.ProcessIdentity) (bool, error) {
	swapped := false
	process := domain.ProcessIdentity{PID: desired}
	if len(identity) != 0 {
		process = identity[0]
	}
	if desired == 0 {
		process = domain.ProcessIdentity{}
	}
	err := s.write(ctx, "compare and swap network namespace state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE networks SET namespace_pid = ?, namespace_process_start_time = ?, namespace_host_boot_id = ? WHERE id = ? AND namespace_pid = ?`,
			desired, process.StartTime, process.HostBootID, id, expected)
		if err != nil {
			return fmt.Errorf("compare and swap network namespace: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect network namespace comparison: %w", err)
		}
		if rows == 1 {
			swapped = true
			return nil
		}
		if rows != 0 {
			return fmt.Errorf("compare and swap network namespace: updated %d rows", rows)
		}
		var exists int
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM networks WHERE id = ?)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("inspect network namespace target: %w", err)
		}
		if exists == 0 {
			return identifier.ErrNotFound
		}
		return nil
	})
	return swapped, err
}

func (s *Store) ClearNetworkNamespacePID(ctx context.Context, id string, pid int) error {
	return s.write(ctx, "clear network namespace state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE networks SET namespace_pid = 0, namespace_process_start_time = 0, namespace_host_boot_id = '' WHERE id = ? AND namespace_pid = ?`, id, pid)
		if err != nil {
			return fmt.Errorf("clear network namespace: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			var exists int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM networks WHERE id = ?`, id).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return identifier.ErrNotFound
			}
		}
		return nil
	})
}

func (s *Store) CompareAndClearNetworkNamespaceIdentity(ctx context.Context, id string, identity domain.ProcessIdentity) (bool, error) {
	if !identity.Complete() {
		return false, errors.New("network namespace process identity is incomplete")
	}
	cleared := false
	err := s.write(ctx, "compare and clear network namespace state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE networks
SET namespace_pid = 0, namespace_process_start_time = 0, namespace_host_boot_id = ''
WHERE id = ? AND namespace_pid = ? AND namespace_process_start_time = ? AND namespace_host_boot_id = ?`,
			id, identity.PID, identity.StartTime, identity.HostBootID)
		if err != nil {
			return fmt.Errorf("compare and clear network namespace: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect network namespace clear comparison: %w", err)
		}
		if rows == 1 {
			cleared = true
			return nil
		}
		if rows != 0 {
			return fmt.Errorf("compare and clear network namespace: updated %d rows", rows)
		}
		var exists int
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM networks WHERE id = ?)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("inspect network namespace clear target: %w", err)
		}
		if exists == 0 {
			return identifier.ErrNotFound
		}
		return nil
	})
	return cleared, err
}

// ResolveNetwork resolves a network by its identifier or name.
func (s *Store) ResolveNetwork(ctx context.Context, target string) (domain.Network, error) {
	networks, err := s.ListNetworks(ctx)
	if err != nil {
		return domain.Network{}, err
	}
	candidate, err := resolveNetworkCandidate(target, networks)
	if err != nil {
		return domain.Network{}, resourceLookupError("network", target, "ID", "network list", err)
	}
	for _, network := range networks {
		if network.ID == candidate.ID {
			return network, nil
		}
	}
	return domain.Network{}, resourceLookupError("network", target, "ID", "network list", identifier.ErrNotFound)
}

func (s *Store) ListNetworkExports(ctx context.Context) ([]domain.NetworkExport, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.NetworkExport, error) { return listNetworkExports(ctx, r) })
}

func (s *Store) NetworkExport(ctx context.Context, networkID string) (domain.NetworkExport, error) {
	exports, err := s.ListNetworkExports(ctx)
	if err != nil {
		return domain.NetworkExport{}, err
	}
	for _, export := range exports {
		if export.NetworkID == networkID {
			return export, nil
		}
	}
	return domain.NetworkExport{}, identifier.ErrNotFound
}

func (s *Store) AddNetworkExport(ctx context.Context, export domain.NetworkExport) error {
	return s.write(ctx, "add network export state", func(conn *sql.Conn) error {
		if err := insertNetworkExport(ctx, conn, export); err != nil {
			return fmt.Errorf("add network export: %w", err)
		}
		return nil
	})
}

func (s *Store) UpdateNetworkExport(ctx context.Context, export domain.NetworkExport) error {
	return s.write(ctx, "update network export state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE network_exports SET
host_interface = ?, network_interface = ?, host_mac = ?, mtu = ?, desired_state = ?,
operation_state = ?, updated_at = ? WHERE id = ?`, export.HostInterface,
			export.NetworkInterface, export.HostMAC, export.MTU, string(export.DesiredState),
			string(export.OperationState), formatTime(export.UpdatedAt), export.ID)
		if err != nil {
			return fmt.Errorf("update network export: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect network export update: %w", err)
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}

func (s *Store) RemoveNetworkExport(ctx context.Context, id string) error {
	return s.write(ctx, "remove network export state", func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `DELETE FROM network_exports WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("remove network export: %w", err)
		}
		return nil
	})
}

func (s *Store) ListNetworkLinks(ctx context.Context) ([]domain.NetworkLink, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.NetworkLink, error) { return listNetworkLinks(ctx, r) })
}

func (s *Store) NetworkLink(ctx context.Context, networkID string) (domain.NetworkLink, error) {
	links, err := s.ListNetworkLinks(ctx)
	if err != nil {
		return domain.NetworkLink{}, err
	}
	for _, link := range links {
		if link.NetworkID == networkID || link.ID == networkID {
			return link, nil
		}
	}
	return domain.NetworkLink{}, identifier.ErrNotFound
}

func (s *Store) AddNetworkLink(ctx context.Context, link domain.NetworkLink) error {
	return s.write(ctx, "add network link state", func(conn *sql.Conn) error {
		if err := rejectStackNetworkChange(ctx, conn, link.NetworkID); err != nil {
			return err
		}
		if err := rejectStackTeardown(ctx, conn, link.OwnerStack); err != nil {
			return err
		}
		if err := insertNetworkLink(ctx, conn, link); err != nil {
			return fmt.Errorf("add network link: %w", err)
		}
		return nil
	})
}

func (s *Store) UpdateNetworkLink(ctx context.Context, link domain.NetworkLink) error {
	return s.write(ctx, "update network link state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE network_links SET
external_interface = ?, bridge = ?, mtu = ?, owner_stack = ?, desired_state = ?,
operation_state = ?, updated_at = ? WHERE id = ?`, link.ExternalInterface,
			link.Bridge, link.MTU, link.OwnerStack, string(link.DesiredState),
			string(link.OperationState), formatTime(link.UpdatedAt), link.ID)
		if err != nil {
			return fmt.Errorf("update network link: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect network link update: %w", err)
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}

func (s *Store) RemoveNetworkLink(ctx context.Context, id string) error {
	return s.write(ctx, "remove network link state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `DELETE FROM network_links WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("remove network link: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect network link removal: %w", err)
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}

func (s *Store) RemoveNetwork(ctx context.Context, target string) (domain.Network, error) {
	return s.RemoveNetworkIf(ctx, target, nil)
}

// RemoveNetworkIf removes a network only when check still accepts the resolved
// snapshot inside the catalog write transaction.
func (s *Store) RemoveNetworkIf(ctx context.Context, target string, check func(domain.Network) error) (domain.Network, error) {
	var removed domain.Network
	err := s.write(ctx, "remove network state", func(conn *sql.Conn) error {
		networks, err := listNetworks(ctx, conn)
		if err != nil {
			return err
		}
		candidate, err := resolveNetworkCandidate(target, networks)
		if err != nil {
			return resourceLookupError("network", target, "ID", "network list", err)
		}
		for _, network := range networks {
			if network.ID != candidate.ID {
				continue
			}
			if check != nil {
				if err := check(network); err != nil {
					return err
				}
			}
			machines, err := listMachines(ctx, conn)
			if err != nil {
				return err
			}
			var attached []string
			for _, machine := range machines {
				usesNetwork := false
				for _, nic := range machine.NICs {
					if nic.NetworkID == network.ID || nic.NetworkName == network.Name {
						usesNetwork = true
						break
					}
				}
				if !usesNetwork && machine.Runtime != nil {
					for _, nic := range machine.Runtime.NICs {
						if nic.NetworkID == network.ID {
							usesNetwork = true
							break
						}
					}
				}
				if usesNetwork {
					attached = append(attached, fmt.Sprintf("%s  %s", shortReference(machine.ID), machine.Name))
				}
			}
			if len(attached) != 0 {
				sort.Strings(attached)
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network cannot be deleted while machines use it", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "attached machines", Lines: attached}}, Hint: "destroy the attached machines before deleting the network", Cause: ErrNetworkInUse}
			}
			var pairID string
			pairErr := conn.QueryRowContext(ctx, `SELECT p.id
FROM network_pairs p
LEFT JOIN network_pair_segments segment ON segment.pair_id = p.id
WHERE p.local_network_id = ? OR segment.network_id = ?
ORDER BY p.created_at, p.id LIMIT 1`, network.ID, network.ID).Scan(&pairID)
			if pairErr == nil {
				return &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "network cannot be deleted while it belongs to a pair",
					Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "network pair", Value: pairID}},
					Hint:   fmt.Sprintf("run 'sudo vm --state-dir %q network pair remove %s' first, then retry deletion", s.dir, pairID),
					Cause:  ErrNetworkInUse,
				}
			}
			if !errors.Is(pairErr, sql.ErrNoRows) {
				return fmt.Errorf("inspect network pair dependency: %w", pairErr)
			}
			links, err := listNetworkLinks(ctx, conn)
			if err != nil {
				return err
			}
			for _, link := range links {
				if link.NetworkID == network.ID {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network cannot be deleted while it has a managed link", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "external interface", Value: link.ExternalInterface}}, Hint: fmt.Sprintf("run 'sudo vm --state-dir %q network link remove %s' first, then retry destruction", s.dir, network.Name), Cause: ErrNetworkInUse}
				}
			}
			exports, err := listNetworkExports(ctx, conn)
			if err != nil {
				return err
			}
			for _, export := range exports {
				if export.NetworkID == network.ID && (export.DesiredState == domain.ExportVisible || export.OperationState == domain.ExportApplying) {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network cannot be deleted while it is exported", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Hint: fmt.Sprintf("run 'sudo vm --state-dir %q network unexport %s' first, then retry destruction", s.dir, network.Name), Cause: ErrNetworkInUse}
				}
			}
			if err := recordStackNetworkCleanup(ctx, conn, network); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `DELETE FROM networks WHERE id = ?`, network.ID); err != nil {
				return fmt.Errorf("remove network %q: %w", network.Name, err)
			}
			removed = network
			return nil
		}
		return resourceLookupError("network", target, "ID", "network list", identifier.ErrNotFound)
	})
	return removed, err
}
