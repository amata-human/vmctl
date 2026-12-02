// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package tpmclear

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The offline emulator has exited and the machine claim excludes other writers.
// Sync every state file before the containing directory and the request unlink.
func syncTPMState(path string) (result error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	return syncStateDirectory(root, ".")
}

func syncStateDirectory(root *os.Root, path string) (result error) {
	dir, err := root.Open(path)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, dir.Close()) }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := filepath.Join(path, entry.Name())
		if entry.IsDir() {
			if err := syncStateDirectory(root, name); err != nil {
				return err
			}
			continue
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("TPM state entry %s is not a regular file", name)
		}
		file, err := root.Open(name)
		if err != nil {
			return err
		}
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			return fmt.Errorf("synchronize TPM state file %s: %w", name, err)
		}
	}
	return dir.Sync()
}
