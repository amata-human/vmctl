// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/invocation"
)

type shutdownWait struct{ wake context.CancelCauseFunc }

// WatchShutdown registers before the owner checks durable intent. This also
// catches a force request arriving between the state read and the exit wait.
func (s *Store) WatchShutdown(ctx context.Context, id string) (context.Context, func()) {
	wait, cancel := context.WithCancelCause(ctx)
	registration := &shutdownWait{wake: cancel}
	s.operationMu.Lock()
	if s.shutdownWaits == nil {
		s.shutdownWaits = make(map[string]map[*shutdownWait]struct{})
	}
	if s.shutdownWaits[id] == nil {
		s.shutdownWaits[id] = make(map[*shutdownWait]struct{})
	}
	s.shutdownWaits[id][registration] = struct{}{}
	s.operationMu.Unlock()
	return wait, func() {
		s.operationMu.Lock()
		delete(s.shutdownWaits[id], registration)
		if len(s.shutdownWaits[id]) == 0 {
			delete(s.shutdownWaits, id)
		}
		s.operationMu.Unlock()
		cancel(nil)
	}
}

func (s *Store) WakeShutdown(id string) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	for wait := range s.shutdownWaits[id] {
		wait.wake(invocation.ErrShutdownWaitInterrupted)
	}
}

func saveForceStop(ctx context.Context, conn *sql.Conn, id, request string) error {
	res, err := conn.ExecContext(ctx, "UPDATE machines SET desired_state='stopped', force_stop_id=? WHERE id=?", request, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return identifier.ErrNotFound
	}
	_, err = conn.ExecContext(ctx, "DELETE FROM machine_boot_intents WHERE machine_id=?", id)
	return err
}

func (s *Store) RequestForceStop(ctx context.Context, id, request string) (string, error) {
	err := s.writeWithEvents(ctx, machineEvents{powerChanged: true}, "request forced machine stop", func(conn *sql.Conn) error {
		// A replay of the displaced BMC restart must not rearm the boot.
		if _, err := conn.ExecContext(ctx, `UPDATE power_operations SET status='failed',phase=NULL,failure_code='superseded_by_kill',failure_summary='machine was explicitly killed',recommended_action=NULL,updated_at=? WHERE target_machine_id=? AND status IN ('accepted','running') AND action != 'ForceOff'`, formatTime(time.Now().UTC()), id); err != nil {
			return err
		}
		var pending sql.NullString
		if err := conn.QueryRowContext(ctx, "SELECT force_stop_id FROM machines WHERE id=?", id).Scan(&pending); err != nil {
			return err
		}
		if pending.Valid {
			request = pending.String
			return nil
		}
		return saveForceStop(ctx, conn, id, request)
	})
	if err == nil {
		s.WakeShutdown(id)
	}
	return request, err
}

func (s *Store) FinishForceStop(ctx context.Context, id, request string) error {
	return s.writeWithEvents(ctx, machineEvents{id: id, powerChanged: true}, "complete forced machine stop", func(conn *sql.Conn) error {
		at := formatTime(time.Now().UTC())
		res, err := conn.ExecContext(ctx, `UPDATE machines SET desired_state='stopped',force_stop_id=NULL,reconciled_revision=desired_revision,last_observed_state=state,last_reconciled_at=?
WHERE id=? AND force_stop_id=? AND state='stopped'
AND NOT EXISTS (SELECT 1 FROM machine_boot_intents WHERE machine_id=machines.id)
AND NOT EXISTS (SELECT 1 FROM machine_runtimes WHERE machine_id=machines.id)`, at, id, request)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "forced stop changed before completion", Fields: []diagnostic.Field{{Label: "machine", Value: id}}}
		}
		_, err = conn.ExecContext(ctx, `UPDATE power_operations SET status='succeeded',phase=NULL,updated_at=?
WHERE id=? AND target_machine_id=? AND action='ForceOff' AND status IN ('accepted','running')`, at, request, id)
		return err
	})
}
