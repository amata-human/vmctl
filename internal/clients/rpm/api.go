// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package rpm isolates DNF and YUM package administration.
package rpm

import (
	"context"
	"fmt"
)

type Client interface {
	Available() (bool, error)
	Update(context.Context) error
	Install(context.Context, []string) error
}

// RepositoryClient exposes the CRB repository controls needed by native QEMU setup.
type RepositoryClient interface {
	CRBStatus(context.Context) (present, enabled bool, err error)
	EnableCRB(context.Context) error
}

type Error struct {
	Executable string
	Operation  string
	Cause      error
}

func (e *Error) Error() string { return fmt.Sprintf("%s %s: %v", e.Executable, e.Operation, e.Cause) }
func (e *Error) Unwrap() error { return e.Cause }
