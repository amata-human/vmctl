// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// captureOverlay normally copies just the top layer. A legacy standalone root
// needs a temporary full capture to compute its delta safely; that temporary
// disk is removed before any bundle is published and the live graph is untouched.
func (s Service) captureOverlay(ctx context.Context, m domain.Machine, parent domain.Image, path string) (returnErr error) {
	err := s.Runtime.CaptureDisk(ctx, m, parent.DiskPath, path)
	if !errors.Is(err, toolqemu.ErrStandaloneRoot) {
		return err
	}
	temporary, err := os.MkdirTemp(filepath.Dir(path), ".legacy-disk-")
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, os.RemoveAll(temporary)) }()
	full := filepath.Join(temporary, "disk.qcow2")
	if err := measureCapture(ctx, m.Name, "legacy_full_disk", func() error { return s.Runtime.CaptureDisk(ctx, m, "", full) }); err != nil {
		return err
	}
	info, err := s.diskImages().Inspect(ctx, full)
	if err != nil {
		return err
	}
	if info.Format != "qcow2" || info.BackingFilename != "" {
		return failure("legacy capture is not a standalone qcow2 disk", nil)
	}
	if err := s.diskImages().CreateOverlay(ctx, qemuimg.OverlayRequest{BackingPath: full, BackingFormat: "qcow2", Destination: path, Format: "qcow2"}); err != nil {
		return err
	}
	if err := measureCapture(ctx, m.Name, "legacy_delta", func() error {
		return s.diskImages().Rebase(ctx, qemuimg.RebaseRequest{Path: path, Format: "qcow2", BackingPath: parent.DiskPath, BackingFormat: "qcow2"})
	}); err != nil {
		return failure("legacy checkpoint delta cannot be computed", err)
	}
	if err := measureCapture(ctx, m.Name, "legacy_compare", func() error { return s.diskImages().Compare(ctx, full, path) }); err != nil {
		return failure("legacy checkpoint overlay differs from captured disk", err)
	}
	return nil
}
