// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
	"golang.org/x/sys/unix"
)

// Relayer derives overlays from an existing plaintext checkpoint. It leaves the
// input and all live machines untouched, and preserves the checkpoint instant.
// Safe rebase compares the old and new backing content beneath a fresh empty
// overlay, retaining only the sectors necessary to reproduce the captured disk.
func (s Service) Relayer(ctx context.Context, input, output string) (resultErr error) {
	input, err := filepath.Abs(input)
	if err != nil {
		return err
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return err
	}
	if relative, err := filepath.Rel(s.Store.Dir(), output); err != nil || filepath.IsLocal(relative) {
		return failure("bundle destination must be outside the state directory", err)
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return failure("bundle destination must not already exist", err)
	}
	b, err := Read(ctx, input)
	if err != nil {
		return err
	}
	if b.Protection != nil {
		return failure("overlay conversion requires a plaintext checkpoint", nil)
	}
	if b.SSHKey != nil {
		return keyProtectionRequired()
	}
	parents := map[string]domain.Image{}
	for name, m := range b.Machines {
		parent, err := s.resolveBase(ctx, m.Spec.BackingImageHash, m.Spec.Arch)
		if err != nil {
			return failure("checkpoint base cannot be resolved for "+name, err)
		}
		parents[name] = parent
	}
	staging, err := os.MkdirTemp(filepath.Dir(output), ".stack-overlay-")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	root, err := os.OpenRoot(input)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	copyAsset := func(f File) error {
		path := filepath.Join(staging, f.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		return copyChunk(ctx, root, f, path)
	}
	if b.StackYAML != nil {
		if err := copyAsset(*b.StackYAML); err != nil {
			return err
		}
	}
	for _, d := range b.Devices {
		for _, f := range d.Files {
			if err := copyAsset(f); err != nil {
				return err
			}
		}
	}
	for _, media := range b.Media {
		if err := copyAsset(media.File); err != nil {
			return err
		}
	}
	for name, m := range b.Machines {
		parent := parents[name]
		for key, f := range m.Files {
			if key != "disk.qcow2" || m.BaseImage != "" {
				if err := copyAsset(f); err != nil {
					return err
				}
				continue
			}
			source := filepath.Join(input, f.Path)
			info, err := s.diskImages().Inspect(ctx, source)
			if err != nil {
				return err
			}
			if info.Format != "qcow2" || info.BackingFilename != "" {
				return failure("legacy checkpoint disk must be standalone", fmt.Errorf("machine %s", name))
			}
			path := filepath.Join(staging, f.Path)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			if err := s.diskImages().CreateOverlay(ctx, qemuimg.OverlayRequest{BackingPath: source, BackingFormat: "qcow2", Destination: path, Format: "qcow2"}); err != nil {
				return failure("checkpoint delta cannot be created", err)
			}
			// Never use unsafe rebase here: these backing images have different content.
			if err := s.diskImages().Rebase(ctx, qemuimg.RebaseRequest{Path: path, Format: "qcow2", BackingPath: parent.DiskPath, BackingFormat: "qcow2"}); err != nil {
				return failure("checkpoint delta cannot be computed", err)
			}
			if err := s.diskImages().Compare(ctx, source, path); err != nil {
				return failure("checkpoint overlay differs from captured disk", err)
			}
			if err := s.canonicalizeOverlay(ctx, path, parent); err != nil {
				return err
			}
			if err := sealFile(path); err != nil {
				return err
			}
			f, err = describeFile(ctx, staging, f.Path)
			if err != nil {
				return err
			}
			m.Files[key] = f
		}
		m.BaseImage = parent.Hash
		b.Machines[name] = m
	}
	b.Version = Version
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "bundle.json"), data, 0600); err != nil {
		return err
	}
	if err := sealFile(filepath.Join(staging, "bundle.json")); err != nil {
		return err
	}
	if err := filepath.WalkDir(staging, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return syncDir(path)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, output, unix.RENAME_NOREPLACE); err != nil {
		return failure("overlay bundle cannot be published", err)
	}
	return syncDir(filepath.Dir(output))
}
