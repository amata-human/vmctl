// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

type sqlRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const machineColumns = `id, name, image, backing_image_id, backing_image_hash, disk_path, arch, board_type, machine_type,
cpu_model, smbios_manufacturer, smbios_product, smbios_serial, nic_model, firmware, cpus, memory_mib, allow_egress, boot_once_network,
vsock_cid, ssh_user, state, created_at, stack,
config_drive_path`

var errInvalidStateRow = errors.New("invalid saved state row")

func stateDecodeError(cause error) error {
	return fmt.Errorf("%w: %w", errInvalidStateRow, cause)
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func encodeOptionalJSON(value any) (any, error) {
	if value == nil || (reflect.ValueOf(value).Kind() == reflect.Pointer && reflect.ValueOf(value).IsNil()) {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode nested state: %w", err)
	}
	return string(data), nil
}

func decodeOptionalJSON[T any](value sql.NullString, target **T) error {
	if !value.Valid {
		*target = nil
		return nil
	}
	var decoded T
	if err := json.Unmarshal([]byte(value.String), &decoded); err != nil {
		return err
	}
	*target = &decoded
	return nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func formatTime(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func formatOptionalTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return formatTime(value)
}

func parseTime(value string) (time.Time, error) { return time.Parse(time.RFC3339Nano, value) }
