// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/tpmclear"
	"golang.org/x/sync/errgroup"
)

// Capture starts only after the whole group and its shared devices are frozen.
// Workers own separate chunks. The manifest is updated only after every worker
// has returned, including on cancellation, so neither map writes nor thawing can
// race an in-flight capture.
func (s Service) captureMachines(ctx context.Context, stack, staging string, bundle *Bundle, machines []domain.Machine, parents map[string]domain.Image) error {
	workers := s.CaptureWorkers
	if workers == 0 {
		workers = 1
	}
	if workers < 1 || workers > 8 {
		return failure("snapshot capture workers must be between 1 and 8", nil)
	}
	chunks := make([]Machine, len(machines))
	for i, m := range machines {
		chunks[i] = bundle.Machines[m.Name]
	}
	group, workerCtx := errgroup.WithContext(ctx)
	group.SetLimit(workers)
	for i, m := range machines {
		group.Go(func() error {
			if err := workerCtx.Err(); err != nil {
				return err
			}
			if err := s.captureMachine(workerCtx, stack, staging, m, parents[m.Name], &chunks[i]); err != nil {
				return failure("machine checkpoint capture failed", fmt.Errorf("machine %s: %w", m.Name, err))
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	for i, m := range machines {
		bundle.Machines[m.Name] = chunks[i]
	}
	return nil
}

func (s Service) captureMachine(ctx context.Context, stack, staging string, frozen domain.Machine, parent domain.Image, chunk *Machine) (resultErr error) {
	finish := captureStage(ctx, frozen.Name, "machine_total")
	defer func() { finish(resultErr) }()
	if err := validateMachine(frozen); err != nil {
		return err
	}
	if err := s.validateTPM(frozen); err != nil {
		return err
	}
	chunk.Accelerator = string(frozen.Runtime.Accelerator)
	chunk.Spec = frozen
	chunk.Spec.Devices = slices.Clone(frozen.Devices)
	for i := range chunk.Spec.Devices {
		chunk.Spec.Devices[i].Library = ""
	}
	chunk.Spec.Runtime = nil
	base := filepath.Join(stack, frozen.Name)
	dir := filepath.Join(staging, base)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := measureCapture(ctx, frozen.Name, "disk", func() error {
		return s.captureOverlay(ctx, frozen, parent, filepath.Join(dir, "disk.qcow2"))
	}); err != nil {
		return err
	}
	if err := s.canonicalizeOverlay(ctx, filepath.Join(dir, "disk.qcow2"), parent); err != nil {
		return err
	}
	if err := measureCapture(ctx, frozen.Name, "execution", func() error {
		bandwidth := s.MigrationBandwidthMiB
		if bandwidth <= 0 {
			return failure("snapshot migration bandwidth must be positive", nil)
		}
		return s.Runtime.SaveExecution(ctx, frozen, filepath.Join(dir, "execution.bin"), uint64(bandwidth)<<20)
	}); err != nil {
		return err
	}
	for _, name := range []string{"disk.qcow2", "execution.bin"} {
		phase := "seal_hash_" + name
		if s.captured != nil {
			phase = "seal_" + name
		}
		if err := measureCapture(ctx, frozen.Name, phase, func() error {
			if err := sealFile(filepath.Join(dir, name)); err != nil {
				return err
			}
			var file File
			var err error
			if s.captured != nil {
				info, statErr := os.Stat(filepath.Join(dir, name))
				err = statErr
				if err == nil {
					file = File{Path: filepath.Join(base, name), Size: info.Size()}
				}
			} else {
				file, err = describeFile(ctx, staging, filepath.Join(base, name))
			}
			if err != nil {
				return err
			}
			chunk.Files[name] = file
			logging.Info(ctx, "checkpoint asset", "machine", frozen.Name, "asset", name, "bytes", file.Size)
			return nil
		}); err != nil {
			return err
		}
	}
	return measureCapture(ctx, frozen.Name, "auxiliary_state", func() error {
		if frozen.ConfigDrivePath != "" {
			if err := copyFile(ctx, frozen.ConfigDrivePath, filepath.Join(dir, "config-drive.img")); err != nil {
				return err
			}
			file, err := describeFile(ctx, staging, filepath.Join(base, "config-drive.img"))
			if err != nil {
				return err
			}
			chunk.Files["config-drive.img"] = file
		}
		tpmDir := filepath.Join(s.Store.Dir(), "machines", frozen.ID, "tpm")
		if _, err := os.Stat(tpmDir); err == nil {
			if err := filepath.WalkDir(tpmDir, func(path string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				rel, err := filepath.Rel(tpmDir, path)
				if err != nil {
					return err
				}
				if entry.IsDir() {
					return os.MkdirAll(filepath.Join(dir, "tpm", rel), 0700)
				}
				name := filepath.Join("tpm", rel)
				if err := copyFile(ctx, path, filepath.Join(dir, name)); err != nil {
					return err
				}
				file, err := describeFile(ctx, staging, filepath.Join(base, name))
				if err != nil {
					return err
				}
				chunk.Files[name] = file
				return nil
			}); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// The pending clear is a sibling of the TPM directory. Preserve it
		// as a verified chunk so restore recreates it before loading execution.
		pendingClear := filepath.Base(tpmclear.PendingPath(tpmDir))
		if _, err := os.Lstat(tpmclear.PendingPath(tpmDir)); err == nil {
			if err := copyFile(ctx, tpmclear.PendingPath(tpmDir), filepath.Join(dir, pendingClear)); err != nil {
				return err
			}
			file, err := describeFile(ctx, staging, filepath.Join(base, pendingClear))
			if err != nil {
				return err
			}
			chunk.Files[pendingClear] = file
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := syncDir(dir); err != nil {
			return err
		}
		return nil
	})
}
