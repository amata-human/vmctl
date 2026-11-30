// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package nativeqemu

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// Activate validates and registers a preinstalled runtime, then atomically
// selects it for subsequent launches. Running processes keep their executable.
func Activate(ctx context.Context, root, directory, expected string) (string, error) {
	return activate(ctx, root, directory, expected, func(ctx context.Context, path string, m Manifest) error {
		builder := native.Builder{}
		if err := builder.VerifyVersion(ctx, path, m.Version); err != nil {
			return err
		}
		return builder.Verify(ctx, path)
	})
}
func activate(ctx context.Context, root, directory, expected string, verify func(context.Context, string, Manifest) error) (string, error) {
	if root == "" {
		root = Root
	}
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return "", installError("QEMU runtime path cannot be resolved", directory, err)
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", installError("QEMU runtime directory is unavailable", directory, err)
	}
	m, err := ValidateDirectory(ctx, absolute, expected)
	if err != nil {
		return "", err
	}
	if err := verify(ctx, absolute, m); err != nil {
		return "", err
	}
	// #nosec G301 -- Shared runtime executables must be accessible to unprivileged VM users.
	if err := os.MkdirAll(root, 0755); err != nil {
		return "", installError("QEMU runtime registry cannot be created", root, err)
	}
	registered := filepath.Join(root, m.BuildID)
	if registered != absolute {
		if err := os.Symlink(absolute, registered); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return "", installError("QEMU runtime cannot be registered", registered, err)
			}
			existing, err := filepath.EvalSymlinks(registered)
			if err != nil {
				return "", installError("registered QEMU runtime cannot be resolved", registered, err)
			}
			if existing != absolute {
				return "", installError("QEMU build ID is already registered at a different path", registered, nil)
			}
		}
	}
	if err := publish(root, registered); err != nil {
		return "", err
	}
	return absolute, nil
}

// Find selects an exact build when known; version-only legacy snapshots must
// have exactly one matching installed build.
func Find(ctx context.Context, root, buildID, version string) (string, Manifest, error) {
	if root == "" {
		root = Root
	}
	if buildID != "" {
		if !validDigest(buildID) {
			return "", Manifest{}, manifestError("QEMU runtime build ID is invalid", root, nil)
		}
		path := filepath.Join(root, buildID)
		m, err := ValidateDirectory(ctx, path, buildID)
		if err != nil {
			return "", m, missingRuntime(buildID, version, err)
		}
		if version != "" && m.Version != version {
			return "", m, missingRuntime(buildID, version, nil)
		}
		return path, m, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", Manifest{}, missingRuntime(buildID, version, err)
	}
	path := ""
	for _, entry := range entries {
		if !validDigest(entry.Name()) {
			continue
		}
		candidate := filepath.Join(root, entry.Name())
		// Inspect identity first, then verify every byte of the selected candidate.
		data, err := readRuntimeFile(candidate, ManifestName)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} // Pre-manifest installations are not registered runtime artifacts.
		if err != nil {
			return "", Manifest{}, installError("installed QEMU manifest cannot be read", candidate, err)
		}
		m, err := decodeManifest(data)
		if err != nil {
			return "", m, err
		}
		if m.Version != version {
			continue
		}
		if path != "" {
			return "", m, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "multiple QEMU builds match the checkpoint version", Fields: []diagnostic.Field{{Label: "QEMU version", Value: version}}, Hint: "select an exact runtime build ID for this legacy checkpoint"}
		}
		path = candidate
	}
	if path == "" {
		return "", Manifest{}, missingRuntime(buildID, version, nil)
	}
	selected, err := ValidateDirectory(ctx, path, filepath.Base(path))
	return path, selected, err
}

func missingRuntime(id, version string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "checkpoint QEMU runtime is not installed", Fields: []diagnostic.Field{{Label: "required QEMU version", Value: version}, {Label: "required build ID", Value: id}}, Hint: "install and register the matching QEMU runtime, then retry restore", Cause: cause}
}

func decodeManifest(data []byte) (Manifest, error) {
	var m Manifest
	err := json.Unmarshal(data, &m)
	if err != nil {
		return m, manifestError("QEMU runtime manifest is invalid", "", err)
	}
	return m, nil
}
