// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func (s *Store) AddPowerOperation(ctx context.Context, operation domain.PowerOperation) error {
	err := s.write(ctx, "add BMC power operation", func(conn *sql.Conn) error {
		var retry any
		if operation.RetryOfOperationID != "" {
			retry = operation.RetryOfOperationID
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO power_operations (
id, source_bmc_machine_id, target_machine_id, action, status, phase,
retry_of_operation_id, created_at, updated_at, initial_runtime_generation
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, operation.ID,
			operation.SourceBMCMachineID, operation.TargetMachineID, operation.Action,
			operation.Status, nullString(operation.Phase), retry,
			formatTime(operation.CreatedAt.UTC()), formatTime(operation.UpdatedAt.UTC()), nullString(operation.InitialRuntimeGeneration))
		if err != nil {
			return fmt.Errorf("insert BMC power operation: %w", err)
		}
		if operation.Action == domain.PowerActionForceOff {
			return saveForceStop(ctx, conn, operation.TargetMachineID, operation.ID)
		}
		if operation.Action == domain.PowerActionGracefulShutdown {
			if _, err := conn.ExecContext(ctx, `DELETE FROM machine_boot_intents WHERE machine_id=?`, operation.TargetMachineID); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && operation.Action == domain.PowerActionForceOff {
		s.WakeShutdown(operation.TargetMachineID)
	}
	return err
}

func (s *Store) ReplacePowerOperation(ctx context.Context, previousID string, operation domain.PowerOperation) error {
	err := s.writeWithEvents(ctx, machineEvents{powerChanged: true}, "supersede BMC power operation", func(conn *sql.Conn) error {
		formatted := formatTime(operation.CreatedAt.UTC())
		result, err := conn.ExecContext(ctx, `UPDATE power_operations SET
status = 'superseded', phase = NULL, superseded_by_operation_id = NULL,
failure_code = NULL, failure_summary = NULL, recommended_action = NULL,
updated_at = ? WHERE id = ? AND status IN ('accepted', 'running')`, formatted, previousID)
		if err != nil {
			return fmt.Errorf("prepare superseded BMC power operation: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect superseded BMC power operation: %w", err)
		}
		if changed != 1 {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "active BMC power operation changed before supersession"}
		}
		var retry any
		if operation.RetryOfOperationID != "" {
			retry = operation.RetryOfOperationID
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO power_operations (
id, source_bmc_machine_id, target_machine_id, action, status, phase,
retry_of_operation_id, created_at, updated_at, initial_runtime_generation
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, operation.ID,
			operation.SourceBMCMachineID, operation.TargetMachineID, operation.Action,
			operation.Status, nullString(operation.Phase), retry, formatted, formatted, nullString(operation.InitialRuntimeGeneration)); err != nil {
			return fmt.Errorf("insert replacement BMC power operation: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE power_operations
SET superseded_by_operation_id = ? WHERE id = ?`, operation.ID, previousID); err != nil {
			return fmt.Errorf("link superseded BMC power operation: %w", err)
		}
		if operation.Action == domain.PowerActionForceOff {
			return saveForceStop(ctx, conn, operation.TargetMachineID, operation.ID)
		}
		if operation.Action == domain.PowerActionGracefulShutdown {
			_, err := conn.ExecContext(ctx, `DELETE FROM machine_boot_intents WHERE machine_id=?`, operation.TargetMachineID)
			return err
		}
		// Transfer any inherited restart in the same transaction. Recovery may
		// encounter an expired replacement before its lifecycle worker runs;
		// request expiration must not discard the inherited boot reservation.
		if _, err := conn.ExecContext(ctx, `UPDATE machine_boot_intents SET power_operation_id = ?
WHERE machine_id = ? AND power_operation_id = ?`, operation.ID, operation.TargetMachineID, previousID); err != nil {
			return fmt.Errorf("transfer superseded BMC restart intent: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE power_operations SET phase = 'restart_reserved'
WHERE id = ? AND EXISTS (SELECT 1 FROM machine_boot_intents WHERE machine_id = ? AND power_operation_id = ?)`,
			operation.ID, operation.TargetMachineID, operation.ID); err != nil {
			return fmt.Errorf("checkpoint inherited BMC restart reservation: %w", err)
		}
		return nil
	})
	if err == nil && operation.Action == domain.PowerActionForceOff {
		s.WakeShutdown(operation.TargetMachineID)
	}
	return err
}

func (s *Store) PowerOperation(ctx context.Context, id string) (domain.PowerOperation, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.PowerOperation, error) {
		return readPowerOperation(ctx, r, `WHERE id = ?`, id)
	})
}

func (s *Store) ActivePowerOperation(ctx context.Context, targetMachineID string) (domain.PowerOperation, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.PowerOperation, error) {
		return readPowerOperation(ctx, r,
			`WHERE target_machine_id = ? AND status IN ('accepted', 'running') ORDER BY created_at DESC, id DESC LIMIT 1`,
			targetMachineID)
	})
}

func (s *Store) LatestPowerOperation(ctx context.Context, targetMachineID string) (domain.PowerOperation, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.PowerOperation, error) {
		return readPowerOperation(ctx, r,
			`WHERE target_machine_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, targetMachineID)
	})
}

func (s *Store) LatestFailedGracefulRestart(ctx context.Context, targetMachineID string) (domain.PowerOperation, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.PowerOperation, error) {
		return readPowerOperation(ctx, r, `WHERE target_machine_id = ?
AND action = 'GracefulRestart' AND status = 'failed'
ORDER BY created_at DESC, id DESC LIMIT 1`, targetMachineID)
	})
}

func (s *Store) StartPowerOperation(ctx context.Context, id, phase string, updatedAt string) (bool, error) {
	var started bool
	err := s.write(ctx, "start BMC power operation", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE power_operations SET
phase = CASE WHEN phase = 'accepted' OR phase IS NULL THEN ? ELSE phase END,
updated_at = CASE WHEN status = 'accepted' THEN ? ELSE updated_at END, status = 'running'
WHERE id = ? AND status IN ('accepted', 'running')`, phase, updatedAt, id)
		if err != nil {
			return fmt.Errorf("start BMC power operation: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect started BMC power operation: %w", err)
		}
		started = changed == 1
		return nil
	})
	return started, err
}

func (s *Store) SetPowerOperationPhase(ctx context.Context, id, phase, updatedAt string) (domain.PowerOperation, error) {
	var operation domain.PowerOperation
	err := s.write(ctx, "record BMC power phase", func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `UPDATE power_operations SET phase = ?, updated_at = ?
WHERE id = ? AND status IN ('accepted', 'running') AND (phase IS NULL OR phase != ?)`, phase, updatedAt, id, phase); err != nil {
			return err
		}
		var err error
		operation, err = readPowerOperation(ctx, conn, `WHERE id = ?`, id)
		return err
	})
	return operation, err
}

func (s *Store) CompletePowerOperation(ctx context.Context, id string, updatedAt string) error {
	return s.updatePowerOperation(ctx, id, `UPDATE power_operations SET status = 'succeeded', phase = NULL,
failure_code = NULL, failure_summary = NULL, recommended_action = NULL, updated_at = ?
WHERE id = ? AND status IN ('accepted', 'running')`, updatedAt)
}

func (s *Store) FailPowerOperation(ctx context.Context, id, code, summary string, recommended domain.PowerAction, updatedAt string) error {
	var recommendation any
	if recommended != "" {
		recommendation = recommended
	}
	return s.updatePowerOperation(ctx, id, `UPDATE power_operations SET status = 'failed', phase = NULL,
failure_code = ?, failure_summary = ?, recommended_action = ?, updated_at = ?
WHERE id = ? AND status IN ('accepted', 'running')`,
		code, summary, recommendation, updatedAt)
}

// FailPowerRestart is called with the machine operation claim held. The
// request result is terminal, but the accepted boot remains armed until execution
// completes or an explicit stop/delete/supersession cancels it.
func (s *Store) FailPowerRestart(ctx context.Context, id, code, summary string, recommended domain.PowerAction, updatedAt string) error {
	return s.writeWithEvents(ctx, machineEvents{powerChanged: true}, "record BMC request failure", func(conn *sql.Conn) error {
		operation, err := readPowerOperation(ctx, conn, `WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if !operation.Status.Active() {
			return nil
		}
		_, err = conn.ExecContext(ctx, `UPDATE power_operations SET status = 'failed', phase = NULL,
failure_code = ?, failure_summary = ?, recommended_action = ?, updated_at = ? WHERE id = ?`,
			code, summary, nullString(string(recommended)), updatedAt, id)
		return err
	})
}

func (s *Store) SupersedePowerOperation(ctx context.Context, id, replacementID, updatedAt string) error {
	return s.updatePowerOperation(ctx, id, `UPDATE power_operations SET status = 'superseded', phase = NULL,
superseded_by_operation_id = ?, failure_code = NULL, failure_summary = NULL,
recommended_action = NULL, updated_at = ? WHERE id = ? AND status IN ('accepted', 'running')`, replacementID, updatedAt)
}

func (s *Store) updatePowerOperation(ctx context.Context, id, statement string, arguments ...any) error {
	return s.writeWithEvents(ctx, machineEvents{powerChanged: true}, "update BMC power operation", func(conn *sql.Conn) error {
		arguments = append(arguments, id)
		result, err := conn.ExecContext(ctx, statement, arguments...)
		if err != nil {
			return fmt.Errorf("update BMC power operation: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect BMC power operation update: %w", err)
		}
		if changed == 0 {
			return nil
		}
		return nil
	})
}

func readPowerOperation(ctx context.Context, r sqlRunner, where string, arguments ...any) (domain.PowerOperation, error) {
	var operation domain.PowerOperation
	var phase, retry, superseded, failureCode, failureSummary, recommended, generation sql.NullString
	var createdAt, updatedAt string
	err := r.QueryRowContext(ctx, `SELECT id, source_bmc_machine_id,
target_machine_id, action, status, phase, retry_of_operation_id,
superseded_by_operation_id, failure_code, failure_summary,
recommended_action, created_at, updated_at, initial_runtime_generation FROM power_operations `+where,
		arguments...).Scan(&operation.ID, &operation.SourceBMCMachineID,
		&operation.TargetMachineID, &operation.Action, &operation.Status, &phase,
		&retry, &superseded, &failureCode, &failureSummary, &recommended,
		&createdAt, &updatedAt, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PowerOperation{}, identifier.ErrNotFound
	}
	if err != nil {
		return domain.PowerOperation{}, fmt.Errorf("read BMC power operation: %w", err)
	}
	operation.Phase = phase.String
	operation.InitialRuntimeGeneration = generation.String
	operation.RetryOfOperationID = retry.String
	operation.SupersededByOperationID = superseded.String
	operation.RecommendedAction = domain.PowerAction(recommended.String)
	if failureCode.Valid || failureSummary.Valid {
		operation.Failure = &domain.PowerOperationFailure{Code: failureCode.String, Summary: failureSummary.String}
	}
	operation.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return domain.PowerOperation{}, fmt.Errorf("decode BMC power operation creation time: %w", err)
	}
	operation.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return domain.PowerOperation{}, fmt.Errorf("decode BMC power operation update time: %w", err)
	}
	if !operation.Action.Valid() || operation.Status == "" {
		return domain.PowerOperation{}, errInvalidStateRow
	}
	return operation, nil
}
