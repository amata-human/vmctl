// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package passt

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

//go:embed install.sh
var installScript string

const Version = "2026_01_20.386b5f5"
const Executable = "/usr/local/lib/vm/passt/" + Version + "/passt"

// Installer supplies vmctl's required, pinned passt release.
type Installer struct {
	Root           string
	Stdout, Stderr io.Writer
	Run            func(context.Context, subprocess.Spec) error
}

func (i Installer) Install(ctx context.Context) (returnErr error) {
	root := i.Root
	if root == "" {
		root = "/"
	}
	destination := filepath.Dir(filepath.Join(root, Executable))
	if err := os.MkdirAll(destination, 0755); err != nil { // #nosec G301 -- the system executable directory must be traversable by unprivileged vm users
		return installFailure("prepare installation directory", err)
	}
	executable := filepath.Join(destination, "passt")
	if info, err := os.Lstat(executable); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return installFailure("verify existing executable", errors.New("expected a regular executable file"))
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return installFailure("inspect existing executable", err)
	}
	work, err := os.MkdirTemp(destination, ".vm-passt-build-")
	if err != nil {
		return installFailure("prepare build directory", err)
	}
	defer func() {
		if err := os.RemoveAll(work); err != nil {
			returnErr = errors.Join(returnErr, installFailure("remove build directory", err))
		}
	}()
	script := filepath.Join(work, "install.sh")
	if err := os.WriteFile(script, []byte(installScript), 0600); err != nil {
		return installFailure("prepare build script", err)
	}
	run := i.Run
	if run == nil {
		run = subprocess.Run
	}
	if err := run(ctx, subprocess.Spec{Operation: "build passt source release", Executable: "bash", Arguments: []string{script}, Directory: work, Environment: []string{"TMPDIR=" + work, "PASST_VERSION=" + Version}, Stdout: i.Stdout, Stderr: i.Stderr, CaptureOutput: true}); err != nil {
		return installFailure("build source release", err)
	}
	if err := ctx.Err(); err != nil {
		return installFailure("install executable", err)
	}
	if err := os.Rename(filepath.Join(work, "passt"), executable); err != nil {
		return installFailure("install executable", err)
	}
	return nil
}

func installFailure(stage string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
	}
	return &diagnostic.Error{Code: code, Summary: "passt could not be installed", Fields: []diagnostic.Field{{Label: "stage", Value: stage}}, Cause: cause}
}
