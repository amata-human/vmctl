// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package apparmor isolates AppArmor profile administration behind a semantic
// interface.
package apparmor

import (
	"context"
	"fmt"
	"time"
)

type Client interface {
	Available() (bool, error)
	Reload(context.Context, string) error
}

type Operation string

const OperationReload Operation = "apparmor.reload"

const OperationAvailable Operation = "apparmor.available"

type Action struct {
	Sequence  int
	Operation Operation
	Profile   string
	At        time.Time
}

type Error struct {
	Operation Operation
	Started   bool
	Sentinel  error
	Traits    []error
	Reason    string
	Cause     error
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %v", e.Operation, e.Cause) }
func (e *Error) Unwrap() []error {
	if e == nil {
		return nil
	}
	errors := make([]error, 0, 2+len(e.Traits))
	if e.Sentinel != nil {
		errors = append(errors, e.Sentinel)
	}
	errors = append(errors, e.Traits...)
	if e.Cause != nil {
		errors = append(errors, e.Cause)
	}
	return errors
}
