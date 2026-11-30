// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
)

func TestStackCheckpointDispatchDoesNotRequireManifest(t *testing.T) {
	for _, operation := range []string{"freeze", "restore"} {
		t.Run(operation, func(t *testing.T) {
			directory := t.TempDir()
			bundle := filepath.Join(directory, "snapshot")
			called := false
			service := app.StackService{
				FreezeProtected: func(_ context.Context, stack, path, password string) error {
					called = stack == "cluster" && path == bundle
					return nil
				},
				Restore: func(_ context.Context, path string) error { called = path == bundle; return nil },
			}
			var out, errout bytes.Buffer
			command := NewWithRuntimeFactory(&out, &errout, func(context.Context, app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: directory, Stacks: service, Close: func() error { return nil }}, nil
			})
			command.environment = []string{snapshotPasswordVariable + "=test-password"}
			args := []string{"--state-dir", directory, "stack", operation}
			if operation == "freeze" {
				args = append(args, "cluster", "--output", bundle)
			} else {
				args = append(args, bundle)
			}
			if code := command.Run(t.Context(), args); code != 0 || !called {
				t.Fatalf("code %d, called %v: %s", code, called, errout.String())
			}
		})
	}
}

func TestStackSnapshotExistingBundleDispatch(t *testing.T) {
	directory := t.TempDir()
	input, output := filepath.Join(directory, "old"), filepath.Join(directory, "new")
	var out, errout bytes.Buffer
	called := false
	command := NewWithRuntimeFactory(&out, &errout, func(context.Context, app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: directory, Stacks: app.StackService{Relayer: func(_ context.Context, from, to string) error { called = from == input && to == output; return nil }}, Close: func() error { return nil }}, nil
	})
	if code := command.Run(t.Context(), []string{"--state-dir", directory, "stack", "snapshot", "--bundle", input, "--output", output}); code != 0 || !called {
		t.Fatalf("code %d called %v: %s", code, called, errout.String())
	}
}

func TestStackRepairCheckpointDispatch(t *testing.T) {
	directory := t.TempDir()
	input := filepath.Join(directory, "original")
	var out, errout bytes.Buffer
	called := false
	command := NewWithRuntimeFactory(&out, &errout, func(context.Context, app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: directory, Stacks: app.StackService{RepairCheckpoint: func(_ context.Context, stack, path string) error {
			called = stack == "cluster" && path == input
			return nil
		}}, Close: func() error { return nil }}, nil
	})
	if code := command.Run(t.Context(), []string{"--state-dir", directory, "stack", "repair-checkpoint", "cluster", "--bundle", input}); code != 0 || !called {
		t.Fatalf("code=%d called=%v error=%s", code, called, errout.String())
	}
	if out.String() != "cluster: checkpoint metadata repaired\n" {
		t.Fatalf("output=%q", out.String())
	}
}
