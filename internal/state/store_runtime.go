// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/logging"
)

func (s *Store) CompareAndSwapMachineRuntimeIdentity(ctx context.Context, id, generation, pidFile string, identity domain.ProcessIdentity) (bool, error) {
	swapped := false
	err := s.write(ctx, "compare and swap machine runtime process identity", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE machine_runtimes
SET pid = ?, process_start_time = ?, host_boot_id = ?
WHERE machine_id = ? AND generation = ? AND pid_file = ?
  AND (pid = 0 OR process_start_time = 0 OR host_boot_id = '')`, identity.PID, identity.StartTime, identity.HostBootID, id, generation, pidFile)
		if err != nil {
			return fmt.Errorf("compare and swap machine runtime process identity: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect machine runtime identity comparison: %w", err)
		}
		if rows > 1 {
			return fmt.Errorf("compare and swap machine runtime process identity: updated %d rows", rows)
		}
		swapped = rows == 1
		return nil
	})
	if err == nil {
		arguments := []any{"machine_id", id, "runtime_generation", generation, "pid_file", pidFile, "updated", swapped}
		arguments = append(arguments, logging.ProcessIdentity("saved", identity.PID, identity.StartTime, identity.HostBootID)...)
		logging.Debug(ctx, "machine runtime identity compare-and-swap committed", arguments...)
	}
	return swapped, err
}

type RuntimeSnapshot = domain.RuntimeSnapshot

// PreparePendingRuntimeCleanup atomically claims an exact pending runtime for
// cleanup and records the observed process identity. The machine must still be
// stopped and the complete saved runtime snapshot must still match, so a
// runtime promoted by a concurrent lifecycle operation cannot be terminated
// from an older reconciliation observation.
func (s *Store) PreparePendingRuntimeCleanup(ctx context.Context, id string, expected RuntimeSnapshot, identity domain.ProcessIdentity) (bool, error) {
	prepared := false
	err := s.write(ctx, "prepare pending machine runtime cleanup", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE machine_runtimes
SET phase = 'cleaning', pid = ?, process_start_time = ?, host_boot_id = ?
WHERE machine_id = ? AND generation = ? AND phase = ? AND pid_file = ?
  AND pid = ? AND process_start_time = ? AND host_boot_id = ?
  AND EXISTS (SELECT 1 FROM machines WHERE id = machine_runtimes.machine_id AND state = 'stopped')`,
			identity.PID, identity.StartTime, identity.HostBootID,
			id, expected.Generation, string(expected.Phase), expected.PIDFile,
			expected.PID, expected.ProcessStartTime, expected.HostBootID)
		if err != nil {
			return fmt.Errorf("prepare pending machine runtime cleanup: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect pending machine runtime cleanup comparison: %w", err)
		}
		if rows > 1 {
			return fmt.Errorf("prepare pending machine runtime cleanup: updated %d rows", rows)
		}
		prepared = rows == 1
		if prepared {
			return nil
		}
		var exists int
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM machines WHERE id = ?)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("inspect pending machine runtime cleanup target: %w", err)
		}
		if exists == 0 {
			return identifier.ErrNotFound
		}
		return nil
	})
	if err == nil {
		arguments := []any{
			"machine_id", id, "runtime_generation", expected.Generation,
			"runtime_phase", expected.Phase, "pid_file", expected.PIDFile, "updated", prepared,
		}
		arguments = append(arguments, logging.ProcessIdentity("observed", identity.PID, identity.StartTime, identity.HostBootID)...)
		logging.Debug(ctx, "pending machine runtime cleanup compare-and-swap committed", arguments...)
	}
	return prepared, err
}

// ReconcileRuntimes atomically clears active or pending runtime records that
// still match a stale snapshot inspected by the caller. Matching the full
// process identity prevents an older reconciliation pass from stopping a
// machine that has since restarted. A pending runtime already belongs to a
// stopped machine, so only its runtime and observations need removal.
func (s *Store) ReconcileRuntimes(ctx context.Context, stale map[string]RuntimeSnapshot) ([]domain.Machine, error) {
	var reconciled []domain.Machine
	err := s.write(ctx, "reconcile machine runtime state", func(conn *sql.Conn) error {
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		for _, machine := range machines {
			snapshot, ok := stale[machine.ID]
			if !ok || machine.Runtime == nil ||
				machine.Runtime.Generation != snapshot.Generation || machine.Runtime.Phase != snapshot.Phase ||
				machine.Runtime.PIDFile != snapshot.PIDFile || machine.Runtime.PID != snapshot.PID ||
				machine.Runtime.ProcessStartTime != snapshot.ProcessStartTime || machine.Runtime.HostBootID != snapshot.HostBootID {
				continue
			}
			reconciled = append(reconciled, machine)
			changed := int64(1)
			if machine.State != domain.MachineStopped {
				result, err := conn.ExecContext(ctx, `UPDATE machines SET state = 'stopped'
WHERE id = ? AND state != 'stopped' AND EXISTS (
    SELECT 1 FROM machine_runtimes
	WHERE machine_id = machines.id AND generation = ? AND phase = ? AND pid_file = ? AND pid = ?
      AND process_start_time = ? AND host_boot_id = ?
				)`, machine.ID, snapshot.Generation, string(snapshot.Phase), snapshot.PIDFile, snapshot.PID, snapshot.ProcessStartTime, snapshot.HostBootID)
				if err != nil {
					return fmt.Errorf("reconcile machine %q: %w", machine.Name, err)
				}
				changed, err = result.RowsAffected()
				if err != nil {
					return fmt.Errorf("reconcile machine %q: %w", machine.Name, err)
				}
			}
			if changed == 0 {
				reconciled = reconciled[:len(reconciled)-1]
				continue
			}
			if _, err := conn.ExecContext(ctx, `DELETE FROM machine_runtimes WHERE machine_id = ?`, machine.ID); err != nil {
				return fmt.Errorf("clear runtime for machine %q: %w", machine.Name, err)
			}
			if _, err := conn.ExecContext(ctx, `DELETE FROM machine_observations WHERE machine_id = ?`, machine.ID); err != nil {
				return fmt.Errorf("clear observations for machine %q: %w", machine.Name, err)
			}
		}
		return nil
	})
	if err == nil {
		for _, machine := range reconciled {
			logMachineRuntimeTransition(ctx, "stale machine runtime state cleared", machine, runtimeLogStateOf(machine.Runtime), runtimeLogState{})
		}
	}
	return reconciled, err
}

type runtimeLogState struct {
	Present          bool
	Generation       string
	Phase            domain.RuntimePhase
	PIDFile          string
	PID              int
	ProcessStartTime uint64
	HostBootID       string
}

func runtimeLogStateOf(runtime *domain.Runtime) runtimeLogState {
	if runtime == nil {
		return runtimeLogState{}
	}
	return runtimeLogState{
		Present: true, Generation: runtime.Generation, Phase: runtime.Phase, PIDFile: runtime.PIDFile, PID: runtime.PID,
		ProcessStartTime: runtime.ProcessStartTime, HostBootID: runtime.HostBootID,
	}
}

func logMachineRuntimeTransition(ctx context.Context, message string, machine domain.Machine, before, after runtimeLogState) {
	arguments := []any{
		"machine", machine.Name, "machine_id", machine.ID, "state", machine.State,
		"previous_present", before.Present, "previous_generation", before.Generation, "previous_phase", before.Phase, "previous_pid_file", before.PIDFile,
	}
	arguments = append(arguments, logging.ProcessIdentity("previous", before.PID, before.ProcessStartTime, before.HostBootID)...)
	arguments = append(arguments, "current_present", after.Present, "current_generation", after.Generation, "current_phase", after.Phase, "current_pid_file", after.PIDFile)
	arguments = append(arguments, logging.ProcessIdentity("current", after.PID, after.ProcessStartTime, after.HostBootID)...)
	logging.Debug(ctx, message, arguments...)
}
