// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// prepareFilesystem runs only for a new logical identity. Existing storage
// must be opened as-is, never re-created after loss.
func (s Service) prepareFilesystem(d domain.VirtualDevice) (returnErr error) {
	if !d.Descriptor.Filesystem {
		return nil
	}
	if _, err := devicefs.Path(s.Store.Dir(), d.ID); err != nil {
		return err
	}
	root, err := os.OpenRoot(s.Store.Dir())
	if err != nil {
		return unavailable("device filesystem cannot be created", err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			returnErr = errors.Join(returnErr, unavailable("device filesystem directory cannot be closed", err))
		}
	}()
	directory := filepath.Join("devices", d.ID, "files")
	if err := root.MkdirAll(directory, 0700); err != nil {
		return unavailable("device filesystem cannot be created", err)
	}
	// Persist new directory entries before the device identity is committed.
	for current := directory; ; current = filepath.Dir(current) {
		f, err := root.Open(current)
		if err != nil {
			return unavailable("device filesystem cannot be saved", err)
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return unavailable("device filesystem cannot be saved", err)
		}
		if current == "." {
			break
		}
	}
	return s.checkFilesystem(d)
}

func (s Service) checkFilesystem(d domain.VirtualDevice) error {
	if !d.Descriptor.Filesystem {
		return nil
	}
	directory, err := devicefs.Path(s.Store.Dir(), d.ID)
	if err != nil {
		return err
	}
	filesystem, err := devicefs.Open(directory)
	if err != nil {
		return err
	}
	return filesystem.Close()
}
