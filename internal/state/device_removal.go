// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func deviceDeleting(id string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device deletion is in progress", Fields: []diagnostic.Field{{Label: "device ID", Value: id}}, Hint: "retry 'vm stack down' to finish device cleanup"}
}

func requireReadyDevice(ctx context.Context, r sqlRunner, id string) error {
	var phase string
	if err := r.QueryRowContext(ctx, `SELECT phase FROM virtual_devices WHERE id = ?`, id).Scan(&phase); err != nil {
		return err
	}
	if phase != "ready" {
		return deviceDeleting(id)
	}
	return nil
}

// BeginDeviceRemoval fences attachment and pairing in the same transaction
// that proves this device has no remaining machine owner.
func (s *Store) BeginDeviceRemoval(ctx context.Context, id string) error {
	return s.write(ctx, "record virtual device deletion intent", func(r *sql.Conn) error {
		var phase string
		if err := r.QueryRowContext(ctx, `SELECT phase FROM virtual_devices WHERE id = ?`, id).Scan(&phase); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return identifier.ErrNotFound
			}
			return err
		}
		var count int
		if err := r.QueryRowContext(ctx, `SELECT count(*) FROM machine_device_bindings WHERE device_id = ?`, id).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device cannot be deleted while attached", Fields: []diagnostic.Field{{Label: "device ID", Value: id}}, Hint: "destroy the attached machines before retrying device cleanup"}
		}
		_, err := r.ExecContext(ctx, `UPDATE virtual_devices SET phase = 'deleting' WHERE id = ?`, id)
		return err
	})
}

func (s *Store) RemoveDeletingDevice(ctx context.Context, id string) error {
	return s.write(ctx, "remove deleted virtual device state", func(r *sql.Conn) error {
		if err := rejectOwnedDeviceMedia(ctx, r, "", id); err != nil {
			return err
		}
		result, err := r.ExecContext(ctx, `DELETE FROM virtual_devices WHERE id = ? AND phase = 'deleting'`, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}
