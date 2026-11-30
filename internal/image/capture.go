// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
)

type CaptureRequest struct{ Target, Tag string }

type CaptureMachines interface {
	WithCaptureMachine(context.Context, string, func(domain.Machine) (domain.Image, error)) (domain.Image, error)
}

type DiskCapturer interface {
	CaptureDisk(context.Context, domain.Machine, string, string) error
}

func (s ImageService) Capture(ctx context.Context, request CaptureRequest) (domain.Image, error) {
	machines, ok := s.Machines.(CaptureMachines)
	if !ok || s.Capturer == nil || s.Store == nil || s.Disks == nil {
		return domain.Image{}, invalidOperation("image capture dependencies are unavailable")
	}
	if request.Target == "" || request.Tag == "" {
		return domain.Image{}, invalidOperation("image capture requires a machine and tag")
	}
	if err := s.Store.CheckImageBuild(ctx, request.Tag); err != nil {
		return domain.Image{}, err
	}
	return machines.WithCaptureMachine(ctx, request.Target, func(machine domain.Machine) (domain.Image, error) {
		return s.captureMachine(ctx, machine, request.Tag)
	})
}

func (s ImageService) captureMachine(ctx context.Context, machine domain.Machine, tag string) (_ domain.Image, returnErr error) {
	if machine.BackingImageHash == "" {
		return domain.Image{}, captureFailure("machine has no immutable backing image", machine, nil)
	}
	parent, err := s.Store.ResolveImage(ctx, machine.BackingImageHash)
	if err != nil {
		return domain.Image{}, err
	}
	if !parent.Managed || parent.Format != "qcow2" || parent.IdentityVersion < imageartifact.LegacyIdentityVersion || parent.Hash != machine.BackingImageHash || parent.Arch != machine.Arch {
		return domain.Image{}, captureFailure("machine backing image cannot be used as a layer parent", machine, nil)
	}
	chain, err := s.Store.ResolveImageChain(ctx, parent)
	if err != nil {
		return domain.Image{}, err
	}
	if err := verifyImageChain(ctx, s.Store, chain); err != nil {
		return domain.Image{}, err
	}
	id, err := s.newIdentifier()
	if err != nil {
		return domain.Image{}, err
	}
	directory, err := os.MkdirTemp(s.Store.Dir(), "image-capture-")
	if err != nil {
		return domain.Image{}, captureFailure("image capture staging directory could not be created", machine, err)
	}
	// A failed QMP operation can still own the destination. Retain staging on
	// failure rather than unlinking a disk whose writer may still be alive.
	defer func() {
		if returnErr != nil {
			returnErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image capture failed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "retained staging directory", Value: directory}}, Cause: returnErr}
		} else if err := os.RemoveAll(directory); err != nil {
			returnErr = captureFailure("image capture staging directory could not be removed", machine, err)
		}
	}()
	disk := filepath.Join(directory, "disk.qcow2")
	if err := s.Capturer.CaptureDisk(ctx, machine, parent.DiskPath, disk); err != nil {
		return domain.Image{}, err
	}
	info, err := s.Disks.Inspect(ctx, disk)
	if err != nil {
		return domain.Image{}, captureFailure("captured disk could not be inspected", machine, err)
	}
	if info.Format != "qcow2" || filepath.Clean(info.FullBackingFilename) != filepath.Clean(parent.DiskPath) || info.VirtualSizeBytes < parent.VirtualSizeBytes {
		return domain.Image{}, captureFailure("captured disk does not match its immutable parent", machine, nil)
	}
	if err := s.Disks.Rebase(ctx, qemuimg.RebaseRequest{Path: disk, Format: "qcow2", BackingFormat: "qcow2", BackingPath: filepath.Join("..", strings.TrimPrefix(parent.Hash, "sha256:"), filepath.Base(parent.DiskPath)), Unsafe: true}); err != nil {
		return domain.Image{}, captureFailure("captured disk backing reference could not be canonicalized", machine, err)
	}
	image := domain.Image{ID: id, Tag: tag, DiskPath: disk, Format: "qcow2", Arch: machine.Arch, CPUModel: machine.CPUModel, CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, SSHUser: machine.SSHUser, Probes: machine.ImageProbes, ParentHash: parent.Hash, VirtualSizeBytes: info.VirtualSizeBytes, CreatedAt: s.now().UTC()}
	if image.CPUModel == "" {
		image.CPUModel = parent.CPUModel
	}
	if err := ctx.Err(); err != nil {
		return domain.Image{}, err
	}
	return s.Store.PublishImage(ctx, image)
}

func captureFailure(summary string, machine domain.Machine, cause error) error {
	code := diagnostic.CodeInvalidInput
	if cause != nil {
		code = diagnostic.CodeUnavailable
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "parent image hash", Value: machine.BackingImageHash}}, Cause: cause}
}
