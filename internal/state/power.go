// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

var (
	ErrPowerBindingExists = errors.New("power target is already bound")
	ErrPowerSelfBinding   = errors.New("BMC cannot control itself")
)

// ConfigurePowerBinding makes the UUID-to-UUID authorization exact. An empty
// target removes the BMC's binding. Existing creation time is retained when an
// unchanged or retargeted binding is reconciled.
func (s *Store) ConfigurePowerBinding(ctx context.Context, bmcMachineID, targetMachineID string, now time.Time) error {
	if bmcMachineID == "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power binding is invalid", Fields: []diagnostic.Field{{Label: "expected", Value: "a non-empty BMC machine UUID"}}}
	}
	if targetMachineID != "" && bmcMachineID == targetMachineID {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power binding is invalid", Fields: []diagnostic.Field{{Label: "reason", Value: "a BMC cannot control itself"}}, Cause: ErrPowerSelfBinding}
	}
	return s.write(ctx, "configure BMC power binding state", func(conn *sql.Conn) error {
		if targetMachineID == "" {
			if _, err := conn.ExecContext(ctx, `DELETE FROM power_bindings WHERE bmc_machine_id = ?`, bmcMachineID); err != nil {
				return fmt.Errorf("remove BMC power binding: %w", err)
			}
			return nil
		}
		formatted := formatTime(now.UTC())
		_, err := conn.ExecContext(ctx, `INSERT INTO power_bindings (
bmc_machine_id, target_machine_id, created_at, updated_at
) VALUES (?, ?, ?, ?)
ON CONFLICT(bmc_machine_id) DO UPDATE SET
target_machine_id = excluded.target_machine_id,
updated_at = excluded.updated_at`, bmcMachineID, targetMachineID, formatted, formatted)
		if err == nil {
			return nil
		}
		if strings.Contains(err.Error(), "UNIQUE constraint failed: power_bindings.target_machine_id") {
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "machine already has a BMC power controller",
				Fields: []diagnostic.Field{{Label: "target machine ID", Value: targetMachineID}},
				Hint:   "remove the existing power_target relationship before assigning another BMC", Cause: ErrPowerBindingExists,
			}
		}
		return fmt.Errorf("configure BMC power binding: %w", err)
	})
}

// PowerBindingForCID resolves only the durable authorization associated with a
// saved BMC CID. The daemon separately reconciles and verifies that this BMC is
// the live peer before using the result.
func (s *Store) PowerBindingForCID(ctx context.Context, cid uint32) (domain.PowerBinding, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.PowerBinding, error) {
		var binding domain.PowerBinding
		var createdAt, updatedAt string
		err := r.QueryRowContext(ctx, `SELECT binding.bmc_machine_id,
binding.target_machine_id, binding.created_at, binding.updated_at
FROM power_bindings binding
JOIN machines bmc ON bmc.id = binding.bmc_machine_id
WHERE bmc.vsock_cid = ?`, cid).Scan(
			&binding.BMCMachineID, &binding.TargetMachineID, &createdAt, &updatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PowerBinding{}, identifier.ErrNotFound
		}
		if err != nil {
			return domain.PowerBinding{}, fmt.Errorf("find BMC power binding by vsock CID: %w", err)
		}
		binding.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return domain.PowerBinding{}, fmt.Errorf("decode BMC power binding creation time: %w", err)
		}
		binding.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return domain.PowerBinding{}, fmt.Errorf("decode BMC power binding update time: %w", err)
		}
		return binding, nil
	})
}

func (s *Store) ListPowerBindings(ctx context.Context) ([]domain.PowerBinding, error) {
	return readStore(ctx, s, func(r sqlRunner) (bindings []domain.PowerBinding, returnErr error) {
		rows, err := r.QueryContext(ctx, `SELECT bmc_machine_id, target_machine_id,
created_at, updated_at FROM power_bindings ORDER BY created_at, bmc_machine_id`)
		if err != nil {
			return nil, fmt.Errorf("list BMC power bindings: %w", err)
		}
		defer func() {
			if closeErr := rows.Close(); closeErr != nil {
				closeFailure := fmt.Errorf("close BMC power binding rows: %w", closeErr)
				if returnErr == nil {
					returnErr = closeFailure
				} else {
					returnErr = diagnostic.WithRelated(returnErr, closeFailure)
				}
			}
		}()
		for rows.Next() {
			var binding domain.PowerBinding
			var createdAt, updatedAt string
			if err := rows.Scan(&binding.BMCMachineID, &binding.TargetMachineID, &createdAt, &updatedAt); err != nil {
				return nil, fmt.Errorf("scan BMC power binding: %w", err)
			}
			binding.CreatedAt, err = parseTime(createdAt)
			if err != nil {
				return nil, fmt.Errorf("decode BMC power binding creation time: %w", err)
			}
			binding.UpdatedAt, err = parseTime(updatedAt)
			if err != nil {
				return nil, fmt.Errorf("decode BMC power binding update time: %w", err)
			}
			bindings = append(bindings, binding)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate BMC power bindings: %w", err)
		}
		sort.Slice(bindings, func(i, j int) bool {
			if bindings[i].CreatedAt.Equal(bindings[j].CreatedAt) {
				return bindings[i].BMCMachineID < bindings[j].BMCMachineID
			}
			return bindings[i].CreatedAt.Before(bindings[j].CreatedAt)
		})
		return bindings, nil
	})
}
