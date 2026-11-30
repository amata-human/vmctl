// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package acl isolates filesystem ACL administration behind a semantic
// interface.
package acl

import (
	"context"
	"fmt"
	"time"
)

type Client interface {
	GrantReadWrite(context.Context, int, []string) error
}

type Operation string

const (
	OperationGrantReadWrite  Operation = "acl.grant-read-write"
	OperationVerifyReadWrite Operation = "acl.verify-read-write"
)

type Action struct {
	Sequence  int
	Operation Operation
	UserID    int
	Paths     []string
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
