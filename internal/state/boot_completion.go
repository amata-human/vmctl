// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// CompleteBoot commits lifecycle's completion and the associated active request
// in one transaction. A crash after this boundary cannot replay an On operation
// if the guest shuts down before the request worker observes completion.
func (s *Store) CompleteBoot(ctx context.Context, id, intentID string, complete func(*domain.Machine) error) (domain.Machine, error) {
	var result domain.Machine
	err := s.writeWithEvents(ctx, machineEvents{id: id, powerChanged: true}, "complete accepted boot", func(conn *sql.Conn) error {
		machines, err := queryMachines(ctx, conn, `SELECT `+machineColumns+` FROM machines WHERE id=?`, id)
		if err != nil {
			return err
		}
		if len(machines) != 1 {
			return identifier.ErrNotFound
		}
		machine := machines[0]
		if machine.BootIntent == nil || machine.BootIntent.ID != intentID {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "accepted boot intent changed before completion"}
		}
		expectedState := domain.MachineRunning
		if machine.BootIntent.RestoreExecution != "" && machine.BootIntent.LeavePaused {
			expectedState = domain.MachineFrozen
		}
		owner := machine.BootIntent.PowerOperationID
		// The boot reservation owns the revision assigned at admission. A later
		// desired-state write may already be waiting on this same machine.
		var revision sql.NullInt64
		if err := conn.QueryRowContext(ctx, "SELECT reconcile_revision FROM machine_boot_intents WHERE machine_id=?", id).Scan(&revision); err != nil {
			return err
		}
		if err := complete(&machine); err != nil {
			return err
		}
		if machine.BootIntent != nil || machine.Runtime == nil || machine.Runtime.Phase != domain.RuntimeRunning || machine.State != expectedState {
			return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "boot completion did not produce an executing runtime"}
		}
		domain.NormalizeMachineNICs(&machine)
		if err := updateMachine(ctx, conn, id, machine); err != nil {
			return fmt.Errorf("commit executing runtime: %w", err)
		}
		at := time.Now().UTC()
		if _, err := conn.ExecContext(ctx, "UPDATE machines SET reconciled_revision=max(reconciled_revision,coalesce(?,reconciled_revision)),last_observed_state=state,last_reconciled_at=? WHERE id=?", revision, formatTime(at), id); err != nil {
			return err
		}
		machine.LastReconciledAt = &at
		machine.LastObservedState = machine.State
		if owner != "" {
			if _, err := conn.ExecContext(ctx, `UPDATE power_operations SET status='succeeded',phase=NULL,failure_code=NULL,failure_summary=NULL,recommended_action=NULL,updated_at=? WHERE id=? AND status IN ('accepted','running')`, formatTime(machine.Runtime.StartedAt), owner); err != nil {
				return fmt.Errorf("complete accepted power operation: %w", err)
			}
		}
		result = machine
		return nil
	})
	return result, err
}
