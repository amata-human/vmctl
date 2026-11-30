// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// SetStackDeviceLifecycle is called while the stack operation claim is held.
// Revocation is durable before stack stop or teardown touches a machine.
func (s *Store) SetStackDeviceLifecycle(ctx context.Context, stack string, enabled bool) error {
	epoch := ""
	if enabled {
		var err error
		epoch, err = identifier.New()
		if err != nil {
			return err
		}
	}
	return s.write(ctx, "set stack device lifecycle authority", func(r *sql.Conn) error {
		if enabled {
			if err := rejectStackTeardown(ctx, r, stack); err != nil {
				return err
			}
		}
		_, err := r.ExecContext(ctx, `UPDATE virtual_devices SET lifecycle_epoch=CASE WHEN ?='' THEN '' WHEN lifecycle_epoch='' THEN ? ELSE lifecycle_epoch END WHERE stack=?`, epoch, epoch, stack)
		return err
	})
}

func (s *Store) DeviceLifecyclePort(ctx context.Context, id, epoch, port, grant string) (domain.DevicePort, error) {
	devices, err := s.ListDevices(ctx)
	if err != nil {
		return domain.DevicePort{}, err
	}
	for _, d := range devices {
		if d.ID != id {
			continue
		}
		if d.Phase != "ready" || epoch == "" || epoch != d.LifecycleEpoch {
			break
		}
		if err := s.CheckStackActive(ctx, d.Stack); err != nil {
			return domain.DevicePort{}, err
		}
		for _, p := range d.Ports {
			if p.MachineID == "" {
				return domain.DevicePort{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device lifecycle attachment was removed"}
			}
		}
		for _, p := range d.Ports {
			if p.Name == port && p.MachineID != "" && d.AllowsOperation(p, grant) {
				return p, nil
			}
		}
	}
	return domain.DevicePort{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device lifecycle attachment authority is unavailable", Fields: []diagnostic.Field{{Label: "device ID", Value: id}, {Label: "port", Value: port}, {Label: "capability", Value: grant}}}
}
