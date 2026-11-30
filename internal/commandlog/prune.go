// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package commandlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// PruneFailureBundles removes saved image-build failure logs from the given
// owner-only bundle directory. It preserves unrelated files and directories,
// including symbolic links, and does not create a missing directory. Returned
// paths include every removed file, even when a later removal fails or the
// context is canceled. Persistence and pruning share a lock so a file is never
// pruned while its failure bundle is still being written.
func PruneFailureBundles(ctx context.Context, directory string) (removed []string, returnErr error) {
	displayDirectory := filepath.Clean(directory)
	failedPath := ""
	defer func() {
		if returnErr == nil {
			return
		}
		code := diagnostic.CodeUnavailable
		if errors.Is(returnErr, os.ErrPermission) {
			code = diagnostic.CodePermission
		} else if errors.Is(returnErr, context.DeadlineExceeded) {
			code = diagnostic.CodeTimeout
		}
		fields := []diagnostic.Field{{Label: "failure bundle directory", Value: displayDirectory}}
		if failedPath != "" {
			fields = append(fields, diagnostic.Field{Label: "failure bundle", Value: failedPath})
		}
		returnErr = &diagnostic.Error{Code: code, Summary: "image build failure bundles could not be pruned", Fields: fields, Cause: returnErr}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bundlePersistence.Lock()
	defer bundlePersistence.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	absolute, _, err := validateDirectory(directory, os.Geteuid(), false, "failure bundle directory")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	displayDirectory = absolute
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
	directoryFile, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() {
		if len(removed) != 0 {
			returnErr = errors.Join(returnErr, directoryFile.Sync())
		}
		returnErr = errors.Join(returnErr, directoryFile.Close())
	}()
	entries, err := directoryFile.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), "image-build-") || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		// Recheck after enumeration: a file may have been removed or replaced
		// by another process. Never follow a link when inspecting a candidate.
		info, err := root.Lstat(entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			failedPath = filepath.Join(absolute, entry.Name())
			return removed, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := root.Remove(entry.Name()); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			failedPath = filepath.Join(absolute, entry.Name())
			return removed, err
		}
		removed = append(removed, filepath.Join(absolute, entry.Name()))
	}
	return removed, nil
}
