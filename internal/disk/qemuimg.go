// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package disk

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/action"
	toolqemuimg "github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type Cloner interface {
	Clone(context.Context, domain.Image, string) (string, error)
	Copy(context.Context, string, string) (string, error)
}

type ClonerService struct {
	Client toolqemuimg.Client
}

func NewCloner(client toolqemuimg.Client) ClonerService {
	return ClonerService{Client: client}
}

func (q ClonerService) Observe(ctx context.Context, machine domain.Machine) (domain.MachineDisk, error) {
	client := q.client()
	var info toolqemuimg.Info
	var err error
	if shared, ok := client.(toolqemuimg.SharedInspector); ok {
		info, err = shared.InspectShared(ctx, machine.DiskPath)
	} else {
		info, err = client.Inspect(ctx, machine.DiskPath)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return domain.MachineDisk{}, &diagnostic.Error{
				Code: diagnostic.CodeTimeout, Summary: "machine disk inspection timed out",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: machine.DiskPath}},
				Hint:   "retry the command or increase timeouts.runtime-observation in .vm.cfg", Cause: err,
			}
		}
		if errors.Is(err, context.Canceled) {
			return domain.MachineDisk{}, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "machine disk inspection was canceled",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: machine.DiskPath}},
				Cause:  err,
			}
		}
		if errors.Is(err, toolqemuimg.ErrNotInstalled) {
			return domain.MachineDisk{}, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "machine disk tool is not installed",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "required executable", Value: "qemu-img"}},
				Hint:   "install qemu-img and retry", Cause: err,
			}
		}
		return domain.MachineDisk{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine disk could not be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: machine.DiskPath}, {Label: "disk tool", Value: "qemu-img"}},
			Cause:  err,
		}
	}
	return domain.MachineDisk{AllocatedSizeBytes: info.ActualSizeBytes, VirtualSizeBytes: info.VirtualSizeBytes}, nil
}

func (q ClonerService) Copy(ctx context.Context, source, machineDir string) (string, error) {
	if err := action.Do(ctx, "create machine storage directory", func() error {
		return os.MkdirAll(machineDir, 0o700)
	}); err != nil {
		return "", diskPathError("machine storage directory cannot be created", machineDir, err)
	}
	destination := filepath.Join(machineDir, "disk.qcow2")
	if err := q.client().Convert(ctx, toolqemuimg.ConvertRequest{Source: source, Destination: destination, Format: "qcow2"}); err != nil {
		return "", diskToolError("machine disk could not be copied", destination, err)
	}
	return destination, nil
}

func (q ClonerService) Clone(ctx context.Context, image domain.Image, machineDir string) (string, error) {
	if err := action.Do(ctx, "create machine storage directory", func() error {
		return os.MkdirAll(machineDir, 0o700)
	}); err != nil {
		return "", diskPathError("machine storage directory cannot be created", machineDir, err)
	}
	destination := filepath.Join(machineDir, "disk.qcow2")
	if err := q.client().CreateOverlay(ctx, toolqemuimg.OverlayRequest{
		BackingPath: image.DiskPath, BackingFormat: image.Format,
		Destination: destination, Format: "qcow2",
	}); err != nil {
		structured := diskToolError("machine disk overlay could not be created", destination, err)
		structured.Fields = append([]diagnostic.Field{{Label: "image", Value: image.Tag}}, structured.Fields...)
		return "", structured
	}
	return destination, nil
}

func (q ClonerService) client() toolqemuimg.Client {
	if q.Client == nil {
		return toolqemuimg.NewLive()
	}
	return q.Client
}

func diskPathError(summary, path string, cause error) error {
	reason := "filesystem error"
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		reason, code = "permission denied", diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "reason", Value: reason}}, Hint: "verify ownership and permissions for the state directory", Cause: cause}
}

func diskToolError(summary, destination string, cause error) *diagnostic.Error {
	if errors.Is(cause, toolqemuimg.ErrNotInstalled) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine disk tool is not installed", Fields: []diagnostic.Field{{Label: "required executable", Value: "qemu-img"}}, Hint: "install qemu-img and retry", Cause: cause}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{{Label: "destination", Value: destination}, {Label: "disk tool", Value: "qemu-img"}}, Cause: cause}
}
