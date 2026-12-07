// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

type machineWait struct {
	id, observed, operation string
	done                    chan struct{}
	result                  domain.MachineWaitResult
	err                     error
}

func (s *Store) WaitMachine(ctx context.Context, target, observed, operation string) (domain.MachineWaitResult, error) {
	w, err := s.registerWait(ctx, target, observed, operation)
	if err != nil {
		return domain.MachineWaitResult{}, err
	}
	defer s.removeWait(w)
	select {
	case <-w.done:
		return w.result, w.err
	case <-ctx.Done():
		return domain.MachineWaitResult{}, ctx.Err()
	}
}

func (s *Store) registerWait(ctx context.Context, target, observed, operation string) (*machineWait, error) {
	w := &machineWait{observed: observed, operation: operation, done: make(chan struct{})}
	db, err := s.database(ctx)
	if err != nil {
		return nil, err
	}
	err = s.withDatabaseLock(ctx, db, func(current *sql.DB) error {
		machine, err := resolveMachine(ctx, current, target)
		if err != nil {
			return stateReadError("resolve machine for wait", err)
		}
		w.id = machine.ID
		if operation != "" {
			if w.checkOperation(ctx, current) {
				return w.err
			}
		} else if w.matches(&machine) {
			settled, err := waitSnapshotSettled(ctx, current, &machine)
			if err != nil {
				return err
			}
			if settled {
				w.result.Machine = &machine
				close(w.done)
				return nil
			}
		}
		if s.waiters == nil {
			s.waiters = make(map[*machineWait]struct{})
		}
		s.waiters[w] = struct{}{}
		return nil
	})
	if err != nil {
		s.removeWait(w)
		return nil, err
	}
	return w, nil
}

func waitSnapshotSettled(ctx context.Context, db *sql.DB, m *domain.Machine) (bool, error) {
	if m.LastReconciledAt == nil || m.BootIntent != nil || m.ForceStopID != "" {
		return false, nil
	}
	var settled bool
	if err := db.QueryRowContext(ctx, "SELECT reconciled_revision = desired_revision FROM machines WHERE id=?", m.ID).Scan(&settled); err != nil {
		return false, stateReadError("check machine reconciliation revision for wait", err)
	}
	return settled, nil
}

func (s *Store) removeWait(w *machineWait) {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	delete(s.waiters, w)
}

func (w *machineWait) checkOperation(ctx context.Context, r sqlRunner) bool {
	op, err := readPowerOperation(ctx, r, "WHERE id=?", w.operation)
	if errors.Is(err, identifier.ErrNotFound) {
		err = &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "power operation not found", Fields: []diagnostic.Field{{Label: "operation", Value: w.operation}}, Cause: err}
	} else if err != nil {
		err = stateReadError("read watched power operation", err)
	} else if op.TargetMachineID != w.id {
		err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "power operation belongs to another machine", Fields: []diagnostic.Field{{Label: "operation", Value: w.operation}, {Label: "machine", Value: w.id}}}
	}
	if err == nil && op.Status.Active() {
		return false
	}
	w.err = err
	w.result.Operation = &op
	close(w.done)
	return true
}

// Called under the database lock, after COMMIT, before another writer can replace the snapshot.
func (s *Store) notifyWaiters(ctx context.Context, db *sql.DB, events machineEvents) {
	var snapshot *domain.Machine
	var settled bool
	var readErr error
	for w := range s.waiters {
		if w.operation != "" {
			if events.powerChanged && w.checkOperation(ctx, db) {
				delete(s.waiters, w)
			}
			continue
		}
		if w.id != events.id || (events.readinessOnly && w.observed != "ready") {
			continue
		}
		if snapshot == nil && readErr == nil {
			var m domain.Machine
			m, readErr = readMachineByID(ctx, db, events.id)
			snapshot = &m
			if readErr == nil {
				settled, readErr = waitSnapshotSettled(ctx, db, snapshot)
			}
		}
		if readErr == nil && (!settled || !w.matches(snapshot)) {
			continue
		}
		w.err = readErr
		w.result.Machine = snapshot
		delete(s.waiters, w)
		close(w.done)
	}
}
func (w *machineWait) matches(m *domain.Machine) bool {
	if w.observed != "ready" {
		return string(m.LastObservedState) == w.observed
	}
	obs := m.ReadinessObservation
	return m.LastObservedState == domain.MachineRunning && m.Runtime != nil && obs != nil && obs.BootID != "" && obs.BootID == m.Runtime.BootID && obs.Status == domain.ProbeHealthy
}
