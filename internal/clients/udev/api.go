// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package udev isolates udev rule administration behind a semantic interface.
package udev

import (
	"context"
	"fmt"
	"time"
)

type Client interface {
	ReloadRules(context.Context) error
	Settle(context.Context) error
}

type Operation string

const (
	OperationReloadRules Operation = "udev.reload-rules"
	OperationSettle      Operation = "udev.settle"
)

type Action struct {
	Sequence  int
	Operation Operation
	At        time.Time
}

type Error struct {
	Operation Operation
	Cause     error
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %v", e.Operation, e.Cause) }
func (e *Error) Unwrap() error { return e.Cause }
