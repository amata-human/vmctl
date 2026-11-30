// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package qemuimg isolates qemu-img behavior behind a semantic interface.
// Callers describe disk transformations; only this package constructs
// qemu-img command lines.
package qemuimg

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type Client interface {
	CreateOverlay(context.Context, OverlayRequest) error
	Convert(context.Context, ConvertRequest) error
	Inspect(context.Context, string) (Info, error)
	Rebase(context.Context, RebaseRequest) error
}

// SharedInspector reads metadata from a disk that may be open by a running VM.
// Implementations must not obtain write access or mutate the disk.
type SharedInspector interface {
	InspectShared(context.Context, string) (Info, error)
}

type OverlayRequest struct {
	BackingPath   string
	BackingFormat string
	Destination   string
	Format        string
}

type ConvertRequest struct {
	Source      string
	Destination string
	Format      string
	Sparse      bool
}

type Info struct {
	Path                string
	Format              string
	VirtualSizeBytes    int64
	ActualSizeBytes     int64
	BackingFilename     string
	FullBackingFilename string
}

type RebaseRequest struct {
	Path          string
	Format        string
	BackingPath   string
	BackingFormat string
	Unsafe        bool
}

type Operation string

const (
	OperationCreateOverlay Operation = "qemu-img.create-overlay"
	OperationConvert       Operation = "qemu-img.convert"
	OperationInspect       Operation = "qemu-img.inspect"
	OperationRebase        Operation = "qemu-img.rebase"
	OperationCompare       Operation = "qemu-img.compare"
)

var ErrNotInstalled = errors.New("qemu-img is not installed")

type CommandError struct {
	Operation  Operation
	Executable string
	Missing    bool
	Cause      error
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("%s with %s: %v", e.Operation, e.Executable, e.Cause)
}

func (e *CommandError) Unwrap() error { return e.Cause }

func (e *CommandError) Is(target error) bool {
	return target == ErrNotInstalled && e.Missing || errors.Is(e.Cause, target)
}

type Action struct {
	Sequence  int
	Operation Operation
	Overlay   *OverlayRequest
	Convert   *ConvertRequest
	Inspect   string
	Rebase    *RebaseRequest
	At        time.Time
}
