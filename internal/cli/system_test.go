// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/commandlog"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestSystemPruneUsesSelectedState(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(map[bool]string{false: "older versions", true: "all unused"}[all], func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Store = state.MustNew(t.TempDir())
			t.Cleanup(func() { closeTestStore(t, c.Store) })
			c.Reconciler = nil
			artifactDir := t.TempDir()
			for _, tag := range []string{"used", "unused"} {
				path := filepath.Join(artifactDir, tag+".qcow2")
				if err := os.WriteFile(path, []byte(tag), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := c.Store.AddImage(t.Context(), domain.Image{ID: tag, Tag: tag, DiskPath: path, CreatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.Store.Add(t.Context(), domain.Machine{ID: "machine", Name: "node", Image: "used", State: domain.MachineStopped, CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			_, bundle := commandlog.BeginFailureBundle(t.Context(), filepath.Join(c.Store.Dir(), "failures", "image-build"), "image build", nil)
			result := bundle.Finish(errors.New("test preflight failure"))
			var bundlePath string
			for _, field := range diagnostic.Primary(result).Fields {
				if field.Label == "failure bundle" {
					bundlePath = field.Value
				}
			}
			if bundlePath == "" {
				t.Fatalf("failure bundle missing: %v", result)
			}
			other := filepath.Join(t.TempDir(), "image-build-unrelated.log")
			if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"system", "prune"}
			want := "Removed image versions: 0\nRemoved image-build failure bundles: 1\n"
			if all {
				args = append(args, "-a")
				want = "Removed image versions: 1\nRemoved image-build failure bundles: 1\n"
			}
			if code := c.Run(t.Context(), args); code != 0 || stderr.Len() != 0 || stdout.String() != want {
				t.Fatalf("exit/stdout/stderr = %d/%q/%q; want %q", code, stdout.String(), stderr.String(), want)
			}
			if _, err := os.Stat(bundlePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failure bundle remains: %v", err)
			}
			if _, err := os.Stat(other); err != nil {
				t.Fatalf("unrelated file removed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(artifactDir, "used.qcow2")); err != nil {
				t.Fatalf("used image removed: %v", err)
			}
			_, unusedErr := os.Stat(filepath.Join(artifactDir, "unused.qcow2"))
			if all && !errors.Is(unusedErr, os.ErrNotExist) || !all && unusedErr != nil {
				t.Fatalf("unused image stat = %v, all = %t", unusedErr, all)
			}
		})
	}
}

func TestSystemPruneDispatchesOriginalInvocation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := New(&stdout, &stderr)
	c.executionMode = executionClient
	directory := t.TempDir()
	args := []string{"--state-dir", directory, "system", "prune", "-a"}
	called := false
	c.daemonDispatch = func(_ context.Context, received []string, stateDir string, _ vmdconfig.VMDConfig) (int, error) {
		called = true
		if !reflect.DeepEqual(received, args) || stateDir != directory {
			t.Fatalf("invocation = %v, %q", received, stateDir)
		}
		return 0, nil
	}
	if code := c.Run(t.Context(), args); code != 0 || !called {
		t.Fatalf("exit = %d, dispatched = %t, error = %s", code, called, stderr.String())
	}
}

func TestSystemPruneRunsThroughDaemonAndReportsPartialCleanup(t *testing.T) {
	directory := t.TempDir()
	var stdout, stderr bytes.Buffer
	factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		if !scope.DaemonRequest || scope.StateDir != directory {
			t.Fatalf("scope = %#v", scope)
		}
		return app.Runtime{StateDir: scope.StateDir, System: app.SystemService{Prune: func(_ context.Context, request app.PruneSystemRequest) (app.PruneSystemResponse, error) {
			if !request.All {
				t.Fatal("all intent lost")
			}
			return app.PruneSystemResponse{Images: []domain.Image{{ID: "removed"}}}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "image-build failure bundles could not be removed"}
		}}, Close: func() error { return nil }}, nil
	}
	code, err := RunDaemonCommand(t.Context(), factory, vmd.CommandInvocation{
		Arguments: []string{"system", "prune", "--all"}, Directory: t.TempDir(), StateDir: directory,
		Configuration: vmdconfig.Default(), Stdin: bytes.NewReader(nil), Stdout: &stdout, Stderr: &stderr,
	})
	if code != 1 || err != nil {
		t.Fatalf("exit/error = %d, %v", code, err)
	}
	if want := "Removed image versions: 1\nRemoved image-build failure bundles: 0\n"; stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if want := "vm: image-build failure bundles could not be removed\n"; stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestSystemPruneRejectsPositionalArguments(t *testing.T) {
	var stderr bytes.Buffer
	called := false
	factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: scope.StateDir, System: app.SystemService{Prune: func(context.Context, app.PruneSystemRequest) (app.PruneSystemResponse, error) {
			called = true
			return app.PruneSystemResponse{}, nil
		}}, Close: func() error { return nil }}, nil
	}
	c := NewWithRuntimeFactory(&bytes.Buffer{}, &stderr, factory)
	if code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "system", "prune", "unexpected"}); code != 2 || called {
		t.Fatalf("exit = %d, prune called = %t, error = %s", code, called, stderr.String())
	}
}
