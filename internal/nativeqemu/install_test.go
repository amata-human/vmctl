// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package nativeqemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type fakeBuilder struct {
	builds              int
	buildErr, verifyErr error
	duringBuild         func() error
}

func (b *fakeBuilder) Build(_ context.Context, prefix, destination string) error {
	b.builds++
	if b.duringBuild != nil {
		if err := b.duringBuild(); err != nil {
			return err
		}
	}
	bin := filepath.Join(destination, prefix, "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		return err
	}
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("native frontend"), 0755); err != nil {
			return err
		}
	}
	return b.buildErr
}

func (b *fakeBuilder) Verify(_ context.Context, prefix string) error {
	if b.verifyErr != nil {
		return b.verifyErr
	}
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64"} {
		if _, err := os.Stat(filepath.Join(prefix, "bin", name)); err != nil {
			return err
		}
	}
	return nil
}

func TestInstallRefusesConcurrentPublisher(t *testing.T) {
	root := t.TempDir()
	other := &fakeBuilder{}
	builder := &fakeBuilder{duringBuild: func() error {
		err := (Installer{Root: root, Builder: other}).Install(t.Context())
		want := "native QEMU installation could not be locked\n  installation directory: " + root + "\n  hint: wait for the other host setup command to finish, then retry"
		if !diagnostic.IsCode(err, diagnostic.CodeConflict) || err.Error() != want {
			t.Fatalf("concurrent installation = %v", err)
		}
		return nil
	}}
	if err := (Installer{Root: root, Builder: builder}).Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	if other.builds != 0 {
		t.Fatal("concurrent installer built a runtime")
	}
}

func TestInstallPublishesCompleteBuildAndReusesIt(t *testing.T) {
	root := t.TempDir()
	builder := &fakeBuilder{}
	installer := Installer{Root: root, Builder: builder}
	for range 2 {
		if err := installer.Install(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, isa := range []string{"x86_64", "aarch64"} {
			name := "qemu-system-" + isa
			path, err := resolve(root, name)
			if err != nil || path != filepath.Join(root, "current", "bin", name) {
				t.Fatalf("resolve = %q, %v", path, err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "native frontend" {
				t.Fatalf("published binary = %q, %v", data, err)
			}
		}
	}
	if builder.builds != 1 {
		t.Fatalf("build count = %d", builder.builds)
	}
	if target, err := os.Readlink(filepath.Join(root, "current")); err != nil || target != native.BuildID() {
		t.Fatalf("active build = %q, %v", target, err)
	}
	assertNoTemporaryDirectories(t, root)
}

func TestFailedInstallPreservesCurrentRuntime(t *testing.T) {
	for _, stage := range []string{"build", "verify", "canceled"} {
		t.Run(stage, func(t *testing.T) {
			root := t.TempDir()
			old := filepath.Join(root, "previous")
			if err := os.Mkdir(old, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("previous", filepath.Join(root, "current")); err != nil {
				t.Fatal(err)
			}
			cause := errors.New("frontend failed")
			builder := &fakeBuilder{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch stage {
			case "build":
				builder.buildErr = cause
			case "verify":
				builder.verifyErr = cause
			case "canceled":
				cancel()
				cause = context.Canceled
			}
			err := (Installer{Root: root, Builder: builder}).Install(ctx)
			if !errors.Is(err, cause) {
				t.Fatalf("error = %v", err)
			}
			if target, err := os.Readlink(filepath.Join(root, "current")); err != nil || target != "previous" {
				t.Fatalf("active build = %q, %v", target, err)
			}
			if _, err := os.Stat(filepath.Join(root, native.BuildID())); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed build published: %v", err)
			}
			assertNoTemporaryDirectories(t, root)
		})
	}
}

func TestResolveRequiresManagedInstallation(t *testing.T) {
	root := t.TempDir()
	name := "qemu-system-x86_64"
	if path, err := resolve(root, name); err == nil || path != "" {
		t.Fatalf("fallback = %q, %v", path, err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	path, err := resolve(root, name)
	if path != "" || !errors.Is(err, os.ErrNotExist) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("broken installation = %q, %v", path, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "missing", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "missing", "bin", name), nil, 0644); err != nil {
		t.Fatal(err)
	}
	_, err = resolve(root, name)
	want := "native QEMU executable is not runnable\n  expected path: " + filepath.Join(root, "current", "bin", name) + "\n  hint: rerun 'sudo vm host setup --apply --native-devices'"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func assertNoTemporaryDirectories(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".staging-") || strings.HasPrefix(entry.Name(), ".activate-") {
			t.Errorf("temporary entry remains: %s", entry.Name())
		}
	}
}
