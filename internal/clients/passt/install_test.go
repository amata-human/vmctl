// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package passt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestInstallerPublishesOnlyAfterSuccessfulBuild(t *testing.T) {
	for _, failed := range []bool{false, true} {
		root := t.TempDir()
		destination := filepath.Join(root, Executable)
		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			t.Fatal(err)
		}
		cause := errors.New("compiler failed")
		var work string
		installer := Installer{Root: root, Run: func(_ context.Context, spec subprocess.Spec) error {
			work = spec.Directory
			if spec.Executable != "bash" || len(spec.Arguments) != 1 || filepath.Dir(spec.Arguments[0]) != work || !spec.CaptureOutput {
				t.Fatalf("invocation: %+v", spec)
			}
			if data, err := os.ReadFile(spec.Arguments[0]); err != nil || len(data) == 0 {
				t.Fatalf("embedded script: %v", err)
			}
			if failed {
				return cause
			}
			return os.WriteFile(filepath.Join(work, "passt"), []byte("built"), 0755)
		}}
		err := installer.Install(t.Context())
		want := "built"
		if failed {
			if !errors.Is(err, cause) || err.Error() != "passt could not be installed\n  stage: build source release\n  system error: compiler failed" {
				t.Fatalf("error: %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(destination)
		if failed {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed build published executable %q: %v", data, err)
			}
		} else if err != nil || string(data) != want {
			t.Fatalf("installed content %q: %v", data, err)
		}
		if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("build directory remains: %v", err)
		}
	}
}

func TestInstallerReusesExistingVersionedExecutable(t *testing.T) {
	root := t.TempDir()
	destination := filepath.Join(root, Executable)
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("prebuilt"), 0755); err != nil {
		t.Fatal(err)
	}
	installer := Installer{Root: root, Run: func(context.Context, subprocess.Spec) error {
		t.Fatal("installer rebuilt an existing versioned executable")
		return nil
	}}
	if err := installer.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(destination)
	if err != nil || string(data) != "prebuilt" {
		t.Fatalf("reused executable = %q, %v", data, err)
	}
}

func TestInstallerRejectsIncorrectSourceChecksum(t *testing.T) {
	root := t.TempDir()
	tools := t.TempDir()
	// Stand in for the download only; run the real checksum and abort path.
	if err := os.WriteFile(filepath.Join(tools, "curl"), []byte("#!/bin/sh\nprintf incorrect > source.tar.xz\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	installer := Installer{Root: root, Stdout: io.Discard, Stderr: io.Discard}
	err := installer.Install(t.Context())
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("checksum error cause was lost: %v", err)
	}
	var failure *subprocess.Failure
	want := fmt.Sprintf("passt source checksum did not match\n  expected SHA-256: cc0a86b0ac28e1e5b2a4243bcf7fa84b14dd91c7dc883a78896060111e12d105\n  actual SHA-256: %x\n", sha256.Sum256([]byte("incorrect")))
	if !errors.As(err, &failure) || !strings.Contains(failure.Output, want) {
		t.Fatalf("checksum diagnostic did not preserve expected and actual hashes: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, Executable)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published invalid download: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(filepath.Join(root, Executable)))
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary files retained: %v %v", entries, err)
	}
}
