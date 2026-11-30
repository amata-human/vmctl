// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package systemd isolates service-manager integration behind semantic
// interfaces.
package systemd

import (
	"context"
	"fmt"
)

type Client interface {
	ReloadUser(context.Context) error
	EnableUser(context.Context, string) error
	RestartUser(context.Context, string) error
	DisableUserNow(context.Context, string) error
}

type Operation string

const (
	OperationReloadUser  Operation = "systemd.reload-user"
	OperationEnableUser  Operation = "systemd.enable-user"
	OperationRestartUser Operation = "systemd.restart-user"
	OperationDisableUser Operation = "systemd.disable-user-now"
	OperationNotifyReady Operation = "systemd.notify-ready"
)

type Error struct {
	Operation Operation
	Unit      string
	Cause     error
}

func (e *Error) Error() string {
	if e.Unit == "" {
		return fmt.Sprintf("%s: %v", e.Operation, e.Cause)
	}
	return fmt.Sprintf("%s %s: %v", e.Operation, e.Unit, e.Cause)
}

func (e *Error) Unwrap() error { return e.Cause }
