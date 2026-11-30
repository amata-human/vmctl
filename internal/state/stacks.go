// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

const stackRegistrationColumns = `name, source_path, source_digest, machine_order_json, created_at, updated_at, coalesce(ssh_key_id, '')`

func (s *Store) ListStackRegistrations(ctx context.Context) ([]domain.StackRegistration, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.StackRegistration, error) {
		rows, err := r.QueryContext(ctx, `SELECT `+stackRegistrationColumns+` FROM stack_registrations ORDER BY name`)
		if err != nil {
			return nil, fmt.Errorf("query stack registrations: %w", err)
		}
		var registrations []domain.StackRegistration
		for rows.Next() {
			registration, scanErr := scanStackRegistration(rows)
			if scanErr != nil {
				return nil, closeRows(scanErr, rows)
			}
			registrations = append(registrations, registration)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("close stack registration rows: %w", err)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read stack registrations: %w", err)
		}
		return registrations, nil
	})
}

func (s *Store) StackRegistration(ctx context.Context, name string) (domain.StackRegistration, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.StackRegistration, error) {
		registration, err := scanStackRegistration(r.QueryRowContext(ctx,
			`SELECT `+stackRegistrationColumns+` FROM stack_registrations WHERE name = ?`, name))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.StackRegistration{}, identifier.ErrNotFound
		}
		return registration, err
	})
}

func (s *Store) UpsertStackRegistration(ctx context.Context, registration domain.StackRegistration) error {
	machineOrder, err := json.Marshal(registration.MachineOrder)
	if err != nil {
		return fmt.Errorf("encode stack machine order: %w", err)
	}
	return s.write(ctx, "register stack state", func(conn *sql.Conn) error {
		if err := rejectStackTeardown(ctx, conn, registration.Name); err != nil {
			return err
		}
		if registration.SSHKeyID != "" {
			var old string
			err := conn.QueryRowContext(ctx, "SELECT coalesce(ssh_key_id, '') FROM stack_registrations WHERE name = ?", registration.Name).Scan(&old)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if old != "" && old != registration.SSHKeyID {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack SSH identity changed", Fields: []diagnostic.Field{{Label: "stack", Value: registration.Name}}, Hint: "prepare the stack operation again"}
			}
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO stack_registrations (
name, source_path, source_digest, machine_order_json, created_at, updated_at, ssh_key_id
) VALUES (?, ?, ?, ?, ?, ?, nullif(?, ''))
ON CONFLICT(name) DO UPDATE SET
source_path = excluded.source_path,
source_digest = excluded.source_digest,
machine_order_json = excluded.machine_order_json,
updated_at = excluded.updated_at,
ssh_key_id = coalesce(excluded.ssh_key_id, stack_registrations.ssh_key_id)`, registration.Name, registration.Source,
			registration.SourceDigest, string(machineOrder), formatTime(registration.CreatedAt), formatTime(registration.UpdatedAt), registration.SSHKeyID)
		if err != nil {
			return fmt.Errorf("register stack %q: %w", registration.Name, err)
		}
		return nil
	})
}

func (s *Store) RemoveStackRegistration(ctx context.Context, name string) error {
	return s.write(ctx, "remove stack registration state", func(conn *sql.Conn) error {
		if err := rejectStackTeardown(ctx, conn, name); err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `DELETE FROM stack_registrations WHERE name = ?`, name)
		if err != nil {
			return fmt.Errorf("remove stack registration %q: %w", name, err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect stack registration removal %q: %w", name, err)
		}
		if rows == 0 {
			return identifier.ErrNotFound
		}
		if rows != 1 {
			return fmt.Errorf("remove stack registration %q: deleted %d rows", name, rows)
		}
		return nil
	})
}

func scanStackRegistration(row scanner) (domain.StackRegistration, error) {
	var registration domain.StackRegistration
	var machineOrder, createdAt, updatedAt string
	if err := row.Scan(&registration.Name, &registration.Source, &registration.SourceDigest,
		&machineOrder, &createdAt, &updatedAt, &registration.SSHKeyID); err != nil {
		return registration, err
	}
	if err := json.Unmarshal([]byte(machineOrder), &registration.MachineOrder); err != nil {
		return registration, stateDecodeError(fmt.Errorf("decode stack machine order: %w", err))
	}
	seen := make(map[string]struct{}, len(registration.MachineOrder))
	for _, name := range registration.MachineOrder {
		if name == "" {
			return registration, stateDecodeError(errors.New("stack machine order contains an empty name"))
		}
		if _, exists := seen[name]; exists {
			return registration, stateDecodeError(fmt.Errorf("stack machine order contains duplicate %q", name))
		}
		seen[name] = struct{}{}
	}
	var err error
	registration.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return registration, stateDecodeError(fmt.Errorf("decode stack registration creation time: %w", err))
	}
	registration.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return registration, stateDecodeError(fmt.Errorf("decode stack registration update time: %w", err))
	}
	return registration, nil
}
