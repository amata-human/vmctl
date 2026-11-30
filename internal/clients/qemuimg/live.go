// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemuimg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}

type Live struct {
	runner commandRunner
}

var _ Client = (*Live)(nil)
var _ SharedInspector = (*Live)(nil)

func NewLive() *Live { return &Live{runner: liveRunner{}} }

func (c *Live) CreateOverlay(ctx context.Context, request OverlayRequest) error {
	return c.run(ctx, OperationCreateOverlay, []string{
		"create", "-f", request.Format, "-F", request.BackingFormat,
		"-b", request.BackingPath, request.Destination,
	})
}

func (c *Live) Convert(ctx context.Context, request ConvertRequest) error {
	arguments := []string{"convert"}
	if request.Sparse {
		arguments = append(arguments, "-S", "4k")
	}
	arguments = append(arguments, "-O", request.Format, request.Source, request.Destination)
	return c.run(ctx, OperationConvert, arguments)
}

func (c *Live) Inspect(ctx context.Context, path string) (Info, error) {
	return c.inspect(ctx, path, false)
}

func (c *Live) InspectShared(ctx context.Context, path string) (Info, error) {
	return c.inspect(ctx, path, true)
}

func (c *Live) inspect(ctx context.Context, path string, shared bool) (Info, error) {
	var stdout bytes.Buffer
	arguments := []string{"info", "--output=json"}
	if shared {
		arguments = append(arguments, "--force-share")
	}
	arguments = append(arguments, path)
	err := c.runWithOutput(ctx, OperationInspect, arguments, &stdout)
	if err != nil {
		return Info{}, err
	}
	var value struct {
		Filename            string `json:"filename"`
		Format              string `json:"format"`
		VirtualSize         int64  `json:"virtual-size"`
		ActualSize          int64  `json:"actual-size"`
		BackingFilename     string `json:"backing-filename"`
		FullBackingFilename string `json:"full-backing-filename"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &value); err != nil {
		return Info{}, &CommandError{Operation: OperationInspect, Executable: "qemu-img", Cause: fmt.Errorf("decode qemu-img info: %w", err)}
	}
	if value.Format == "" || value.VirtualSize < 1 {
		return Info{}, &CommandError{Operation: OperationInspect, Executable: "qemu-img", Cause: errors.New("qemu-img info omitted the disk format or virtual size")}
	}
	return Info{
		Path: value.Filename, Format: value.Format, VirtualSizeBytes: value.VirtualSize,
		ActualSizeBytes: value.ActualSize, BackingFilename: value.BackingFilename,
		FullBackingFilename: value.FullBackingFilename,
	}, nil
}

// Compare verifies guest-visible contents, independent of allocation and backing layout.
func (c *Live) Compare(ctx context.Context, source, destination string) error {
	return c.run(ctx, OperationCompare, []string{"compare", "-f", "qcow2", "-F", "qcow2", source, destination})
}

func (c *Live) Rebase(ctx context.Context, request RebaseRequest) error {
	arguments := []string{"rebase"}
	if request.Unsafe {
		arguments = append(arguments, "-u")
	}
	arguments = append(arguments, "-f", request.Format, "-F", request.BackingFormat,
		"-b", request.BackingPath, request.Path)
	return c.run(ctx, OperationRebase, arguments)
}

func (c *Live) run(ctx context.Context, operation Operation, arguments []string) error {
	return c.runWithOutput(ctx, operation, arguments, nil)
}

func (c *Live) runWithOutput(ctx context.Context, operation Operation, arguments []string, stdout io.Writer) error {
	err := action.Do(ctx, operationDescription(operation), func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: operationName(operation), Executable: "qemu-img", Arguments: arguments, Stdout: stdout,
		})
	})
	if err == nil {
		return nil
	}
	return &CommandError{
		Operation: operation, Executable: "qemu-img",
		Missing: errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist),
		Cause:   err,
	}
}

func operationDescription(operation Operation) string {
	switch operation {
	case OperationCreateOverlay:
		return "create QEMU image overlay"
	case OperationConvert:
		return "convert QEMU image"
	case OperationInspect:
		return "inspect QEMU image"
	case OperationCompare:
		return "verify QEMU image content equivalence"
	case OperationRebase:
		return "canonicalize QEMU image backing reference"
	default:
		return "run mutating QEMU image command"
	}
}

func (c *Live) commandRunner() commandRunner {
	if c.runner == nil {
		c.runner = liveRunner{}
	}
	return c.runner
}

func operationName(operation Operation) string {
	switch operation {
	case OperationCreateOverlay:
		return "qemu-img create"
	case OperationConvert:
		return "qemu-img convert"
	case OperationInspect:
		return "qemu-img info"
	case OperationCompare:
		return "qemu-img compare"
	case OperationRebase:
		return "qemu-img rebase"
	default:
		return "qemu-img command"
	}
}
