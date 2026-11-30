// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package apt isolates Debian package administration behind semantic methods.
package apt

import (
	"context"
	"fmt"
	"time"
)

type Client interface {
	Available() (bool, error)
	Update(context.Context) error
	Install(context.Context, []string) error
}

type Operation string

const (
	OperationAvailable Operation = "apt.available"
	OperationUpdate    Operation = "apt.update"
	OperationInstall   Operation = "apt.install"
)

type Action struct {
	Sequence  int
	Operation Operation
	Packages  []string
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
	result := make([]error, 0, 2+len(e.Traits))
	if e.Sentinel != nil {
		result = append(result, e.Sentinel)
	}
	result = append(result, e.Traits...)
	if e.Cause != nil {
		result = append(result, e.Cause)
	}
	return result
}
