// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package module isolates kernel module loading behind a semantic interface.
package module

import (
	"context"
	"fmt"
	"time"
)

type Client interface {
	Available() (bool, error)
	Load(context.Context, string) error
}

type Operation string

const OperationLoad Operation = "module.load"

type Action struct {
	Sequence  int
	Operation Operation
	Module    string
	At        time.Time
}

type Error struct {
	Operation Operation
	Cause     error
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %v", e.Operation, e.Cause) }
func (e *Error) Unwrap() error { return e.Cause }
