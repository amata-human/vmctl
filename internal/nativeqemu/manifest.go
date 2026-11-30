// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package nativeqemu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const ManifestName = "vmctl-runtime.json"

type Manifest struct {
	BuildID          string            `json:"build_id"`
	Version          string            `json:"version"`
	HostArchitecture string            `json:"host_architecture"`
	Files            map[string]string `json:"files"`
}

func validDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}

func manifestError(summary, path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: []diagnostic.Field{{Label: "runtime directory", Value: path}}, Cause: cause}
}

func inventory(ctx context.Context, directory string) (_ map[string]string, resultErr error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, manifestError("QEMU runtime inventory cannot be read", directory, err)
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	files := map[string]string{}
	err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if rel == ManifestName {
			return nil
		}
		// Include internal symlink targets in the manifest and require every link
		// to resolve inside the runtime. Never hash files outside the artifact.
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := root.Readlink(rel)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) {
				return manifestError("QEMU runtime contains an absolute symlink", directory, errors.New(rel))
			}
			resolved, err := filepath.EvalSymlinks(filepath.Join(directory, rel))
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(directory, resolved)
			if err != nil {
				return err
			}
			if !filepath.IsLocal(relative) {
				return manifestError("QEMU runtime symlink escapes its directory", directory, errors.New(rel))
			}
			digest := sha256.Sum256([]byte("symlink:" + target))
			files[filepath.ToSlash(rel)] = hex.EncodeToString(digest[:])
			return nil
		}
		if !entry.Type().IsRegular() {
			return manifestError("QEMU runtime contains a non-regular file", directory, errors.New(rel))
		}
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if err := errors.Join(copyErr, closeErr); err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		return nil, manifestError("QEMU runtime inventory cannot be read", directory, err)
	}
	return files, nil
}

func WriteManifest(ctx context.Context, directory, buildID, version string) error {
	if !validDigest(buildID) || version == "" {
		return manifestError("QEMU runtime identity is invalid", directory, nil)
	}
	files, err := inventory(ctx, directory)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(Manifest{BuildID: buildID, Version: version, HostArchitecture: runtime.GOARCH, Files: files}, "", "  ")
	if err != nil {
		return err
	}
	// #nosec G306 -- The manifest contains public runtime checksums and must be readable by VM users.
	if err := os.WriteFile(filepath.Join(directory, ManifestName), data, 0644); err != nil {
		return manifestError("QEMU runtime manifest cannot be written", directory, err)
	}
	return nil
}

func ValidateDirectory(ctx context.Context, directory, expected string) (Manifest, error) {
	var m Manifest
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return m, manifestError("QEMU runtime directory is unavailable", directory, err)
	}
	directory = canonical
	manifestPath := filepath.Join(directory, ManifestName)
	info, err := os.Lstat(manifestPath)
	if err != nil {
		return m, manifestError("QEMU runtime manifest is unavailable", directory, err)
	}
	if !info.Mode().IsRegular() {
		return m, manifestError("QEMU runtime manifest is not a regular file", directory, nil)
	}
	data, err := readRuntimeFile(directory, ManifestName)
	if err != nil {
		return m, manifestError("QEMU runtime manifest is unavailable", directory, err)
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, manifestError("QEMU runtime manifest is invalid", directory, err)
	}
	if !validDigest(m.BuildID) || m.Version == "" || m.HostArchitecture != runtime.GOARCH || (expected != "" && m.BuildID != expected) {
		return m, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "QEMU runtime identity does not match", Fields: []diagnostic.Field{{Label: "runtime directory", Value: directory}, {Label: "expected build ID", Value: expected}, {Label: "actual build ID", Value: m.BuildID}, {Label: "expected host architecture", Value: runtime.GOARCH}, {Label: "actual host architecture", Value: m.HostArchitecture}}}
	}
	actual, err := inventory(ctx, directory)
	if err != nil {
		return m, err
	}
	if len(actual) != len(m.Files) {
		return m, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "QEMU runtime file inventory changed", Fields: []diagnostic.Field{{Label: "runtime directory", Value: directory}, {Label: "expected files", Value: strconv.Itoa(len(m.Files))}, {Label: "actual files", Value: strconv.Itoa(len(actual))}}}
	}
	names := make([]string, 0, len(m.Files))
	for name := range m.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		digest := m.Files[name]
		if !validDigest(digest) || actual[name] != strings.ToLower(digest) {
			return m, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "QEMU runtime file checksum does not match", Fields: []diagnostic.Field{{Label: "runtime directory", Value: directory}, {Label: "file", Value: name}, {Label: "expected SHA-256", Value: digest}, {Label: "actual SHA-256", Value: actual[name]}}}
		}
	}
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64"} {
		info, err := os.Stat(filepath.Join(directory, "bin", name))
		if err != nil {
			return m, manifestError("QEMU runtime executable is unavailable", directory, err)
		}
		if info.Mode().Perm()&0111 == 0 {
			return m, manifestError("QEMU runtime executable is not runnable", directory, errors.New(name))
		}
	}
	return m, nil
}

// readRuntimeFile confines manifest reads to the selected runtime directory.
func readRuntimeFile(directory, name string) (_ []byte, resultErr error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	return root.ReadFile(name)
}
