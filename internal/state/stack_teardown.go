// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// ClaimStackOperation serializes stack creation and cleanup across processes. The durable
// plan, not the process lock, fences creation and survives daemon restarts.
func (s *Store) ClaimStackOperation(ctx context.Context, stack string) (func() error, error) {
	digest := sha256.Sum256([]byte(stack))
	release, err := s.ClaimMachineOperation(ctx, fmt.Sprintf("stack-operation:%x", digest))
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack operation cannot be claimed", Fields: []diagnostic.Field{{Label: "stack", Value: stack}}, Hint: "wait for the current stack operation to finish and retry", Cause: err}
	}
	return release, nil
}

func stackDeleting(stack string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack teardown is in progress",
		Fields: []diagnostic.Field{{Label: "stack", Value: stack}},
		Hint:   "retry 'vm stack down' to finish cleanup before changing this stack"}
}

func rejectStackTeardown(ctx context.Context, r sqlRunner, stack string) error {
	if stack == "" {
		return nil
	}
	var exists int
	if err := r.QueryRowContext(ctx, "SELECT count(*) FROM stack_teardowns WHERE stack = ?", stack).Scan(&exists); err != nil {
		return err
	}
	if exists != 0 {
		return stackDeleting(stack)
	}
	return nil
}

func (s *Store) CheckStackActive(ctx context.Context, stack string) error {
	_, err := readStore(ctx, s, func(r sqlRunner) (struct{}, error) {
		return struct{}{}, rejectStackTeardown(ctx, r, stack)
	})
	return err
}

func (s *Store) StackTeardown(ctx context.Context, stack string) (domain.StackTeardown, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.StackTeardown, error) {
		return loadStackTeardown(ctx, r, stack)
	})
}

func loadStackTeardown(ctx context.Context, r sqlRunner, stack string) (domain.StackTeardown, error) {
	var plan domain.StackTeardown
	var data string
	err := r.QueryRowContext(ctx, "SELECT plan FROM stack_teardowns WHERE stack = ?", stack).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return plan, identifier.ErrNotFound
	}
	if err != nil {
		return plan, err
	}
	if err := json.Unmarshal([]byte(data), &plan); err != nil {
		return plan, stateDecodeError(err)
	}
	if plan.Stack != stack {
		return plan, stateDecodeError(errors.New("stack teardown ownership changed"))
	}
	return plan, nil
}

func (s *Store) ListStackTeardowns(ctx context.Context) ([]domain.StackTeardown, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.StackTeardown, error) {
		rows, err := r.QueryContext(ctx, "SELECT stack FROM stack_teardowns ORDER BY stack")
		if err != nil {
			return nil, err
		}
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return nil, closeRows(err, rows)
			}
			names = append(names, name)
		}
		if err := closeRows(rows.Err(), rows); err != nil {
			return nil, err
		}
		plans := make([]domain.StackTeardown, 0, len(names))
		for _, name := range names {
			plan, err := loadStackTeardown(ctx, r, name)
			if err != nil {
				return nil, err
			}
			plans = append(plans, plan)
		}
		return plans, nil
	})
}

// BeginStackTeardown checks ownership and commits intent before external effects.
// Repeating it can only strengthen shutdown to force; it cannot widen the scope.
func (s *Store) BeginStackTeardown(ctx context.Context, plan domain.StackTeardown) error {
	return s.write(ctx, "record stack teardown intent", func(r *sql.Conn) error {
		old, err := loadStackTeardown(ctx, r, plan.Stack)
		if err == nil {
			if plan.Force && !old.Force {
				old.Force = true
				return saveStackTeardown(ctx, r, old)
			}
			return nil
		}
		if !errors.Is(err, identifier.ErrNotFound) {
			return err
		}
		for _, group := range teardownGroups(plan) {
			for _, id := range group.ids {
				var owner string
				if err := r.QueryRowContext(ctx, "SELECT stack FROM "+group.table+" WHERE id = ?", id).Scan(&owner); err != nil {
					return err
				}
				if owner != plan.Stack {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack teardown resource ownership changed",
						Fields: []diagnostic.Field{{Label: "stack", Value: plan.Stack}, {Label: "resource ID", Value: id}},
						Hint:   "inspect the stack and retry"}
				}
			}
		}
		return saveStackTeardown(ctx, r, plan)
	})
}

func saveStackTeardown(ctx context.Context, r sqlRunner, plan domain.StackTeardown) error {
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	_, err = r.ExecContext(ctx, "INSERT INTO stack_teardowns(stack,plan) VALUES(?,?) ON CONFLICT(stack) DO UPDATE SET plan=excluded.plan", plan.Stack, string(data))
	return err
}

type teardownGroup struct {
	table string
	ids   []string
}

func teardownGroups(p domain.StackTeardown) []teardownGroup {
	return []teardownGroup{{"machines", p.Machines}, {"networks", p.Networks}, {"volumes", p.Volumes}, {"virtual_devices", p.Devices}}
}

// FinishStackTeardown verifies the current catalog, not the caller's earlier
// snapshot. Required children must be absent before intent can be cleared.
// Retained orphans preserve registration; retained data volumes keep their
// existing stack-down semantics.
func (s *Store) FinishStackTeardown(ctx context.Context, stack string) error {
	return s.write(ctx, "finish stack teardown", func(r *sql.Conn) error {
		plan, err := loadStackTeardown(ctx, r, stack)
		if err != nil {
			return err
		}
		if len(plan.NetworkCleanups) != 0 {
			return pendingStackResource(stack, plan.NetworkCleanups[0].ID)
		}
		for _, group := range teardownGroups(plan) {
			for _, id := range group.ids {
				var count int
				if err := r.QueryRowContext(ctx, "SELECT count(*) FROM "+group.table+" WHERE id = ?", id).Scan(&count); err != nil {
					return err
				}
				if count != 0 {
					return pendingStackResource(stack, id)
				}
			}
		}
		if _, err := r.ExecContext(ctx, `DELETE FROM stack_registrations WHERE name = ?
            AND NOT EXISTS (SELECT 1 FROM machines WHERE stack = ?)
            AND NOT EXISTS (SELECT 1 FROM networks WHERE stack = ?)
            AND NOT EXISTS (SELECT 1 FROM virtual_devices WHERE stack = ?)
            AND NOT EXISTS (SELECT 1 FROM volumes WHERE stack = ? AND phase = 'deleting')`, stack, stack, stack, stack, stack); err != nil {
			return err
		}
		_, err = r.ExecContext(ctx, "DELETE FROM stack_teardowns WHERE stack = ?", stack)
		return err
	})
}

// Reject a new runtime reservation while allowing observation and cleanup of
// an already-reserved runtime. Machine lifecycle claims serialize its effects.
func rejectNewStackRuntime(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if machine.Stack == "" || machine.Runtime == nil {
		return nil
	}
	if adoption, ok := ctx.Value(cleanupRuntimeAdoptionKey{}).(cleanupRuntimeAdoption); ok &&
		adoption.machineID == machine.ID && adoption.generation == machine.Runtime.Generation &&
		machine.State == domain.MachineStopped && machine.Runtime.Phase == domain.RuntimeCleaning {
		return nil
	}
	var generation string
	err := r.QueryRowContext(ctx, "SELECT generation FROM machine_runtimes WHERE machine_id = ?", machine.ID).Scan(&generation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if errors.Is(err, sql.ErrNoRows) || generation != machine.Runtime.Generation {
		return rejectStackTeardown(ctx, r, machine.Stack)
	}
	return nil
}

func rejectStackNetworkChange(ctx context.Context, r sqlRunner, networkID string) error {
	var stack string
	if err := r.QueryRowContext(ctx, "SELECT stack FROM networks WHERE id = ?", networkID).Scan(&stack); err != nil {
		return fmt.Errorf("inspect network owner: %w", err)
	}
	return rejectStackTeardown(ctx, r, stack)
}

// Only the explicit cleanup-adoption API can admit a newly discovered runtime
// through the teardown fence. It cannot reserve a boot or mark a guest running.
type cleanupRuntimeAdoptionKey struct{}
type cleanupRuntimeAdoption struct{ machineID, generation string }

func (s *Store) AdoptMachineRuntimeForCleanup(ctx context.Context, id string, runtime domain.Runtime) error {
	identity := domain.ProcessIdentity{PID: runtime.PID, StartTime: runtime.ProcessStartTime, HostBootID: runtime.HostBootID}
	if !identity.Complete() || runtime.Generation == "" || runtime.PIDFile == "" || runtime.QMPPath == "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "discovered runtime cleanup identity is incomplete", Fields: []diagnostic.Field{{Label: "machine ID", Value: id}}}
	}
	runtime.Phase = domain.RuntimeCleaning
	ctx = context.WithValue(ctx, cleanupRuntimeAdoptionKey{}, cleanupRuntimeAdoption{id, runtime.Generation})
	_, err := s.Update(ctx, id, func(machine *domain.Machine) error {
		if machine.Runtime != nil || machine.BootIntent != nil {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine changed before discovered runtime cleanup", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}}
		}
		machine.Runtime = &runtime
		machine.State = domain.MachineStopped
		return nil
	})
	return err
}
