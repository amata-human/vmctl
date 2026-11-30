// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestStackV1RunRejectsBeforeRuntimeOrDispatch(t *testing.T) {
	path, err := filepath.Abs("testdata/stack-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct {
		name string
		mode executionMode
	}{{"local", executionLocal}, {"client", executionClient}, {"daemon", executionDaemon}} {
		for _, operation := range []string{"build", "push", "pull", "up", "ps", "stop", "down"} {
			t.Run(mode.name+"/"+operation, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				accessed := false
				factory := func(context.Context, app.Scope) (app.Runtime, error) {
					accessed = true
					return app.Runtime{}, errors.New("runtime must not be initialized")
				}
				command := NewWithRuntimeFactory(&stdout, &stderr, factory)
				command.executionMode = mode.mode
				command.workingDirectory = filepath.Dir(path)
				command.daemonDispatch = func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error) {
					accessed = true
					return 1, errors.New("daemon must not be contacted")
				}
				stateDirectory := filepath.Join(t.TempDir(), "state")
				command.daemonStateDirectory = stateDirectory
				code := command.Run(t.Context(), []string{"--state-dir", stateDirectory, "stack", operation, "-f", filepath.Base(path)})
				want := "vm: stack format 1.0 runtime operations are not implemented\n  stack: _lab\n  source: " + path +
					"\n  command: vm stack " + operation + "\n  hint: use 'vm stack validate' or 'vm stack config' to check this stack\n"
				if code != 1 || stderr.String() != want || stdout.Len() != 0 || accessed {
					t.Fatalf("exit=%d accessed=%v stdout=%q stderr=%q; want %q", code, accessed, stdout.String(), stderr.String(), want)
				}
				if _, err := os.Stat(stateDirectory); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("state was created before rejection: %v", err)
				}
			})
		}
	}
}

func TestStackRuntimePreflightPreservesLegacyAndRegisteredDispatch(t *testing.T) {
	for _, test := range []struct {
		name, manifest string
		arguments      []string
	}{
		{"legacy", "version: \"0.7\"\nname: _lab\nvms: {_node: {image: base}}\n", []string{"up"}},
		{"missing", "", []string{"up"}},
		{"registered down", "version: \"1.0\"\nnetworks: {_lan: {}}\n", []string{"down", "registered"}},
		{"bundle push", "version: \"1.0\"\nnetworks: {_lan: {}}\n", []string{"push", "--bundle", "checkpoint", "example.com/stack:latest"}},
		{"bundle pull", "version: \"1.0\"\nnetworks: {_lan: {}}\n", []string{"pull", "--output", "checkpoint", "example.com/stack:latest"}},
		{"registered identity", "version: \"1.0\"\nnetworks: {_lan: {}}\n", []string{"identity", "registered"}},
		{"legacy checkpoint restore", "version: \"1.0\"\nnetworks: {_lan: {}}\n", []string{"restore", "--allow-legacy-qemu-version", "checkpoint"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			directory := t.TempDir()
			if test.manifest != "" {
				if err := os.WriteFile(filepath.Join(directory, "vm.yaml"), []byte(test.manifest), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command := New(&stdout, &stderr)
			command.workingDirectory = directory
			command.executionMode = executionClient
			dispatched := false
			command.daemonDispatch = func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error) {
				dispatched = true
				return 0, nil
			}
			args := append([]string{"--state-dir", filepath.Join(directory, "state"), "stack"}, test.arguments...)
			if code := command.Run(t.Context(), args); code != 0 || !dispatched || stderr.Len() != 0 {
				t.Fatalf("exit=%d dispatched=%v stderr=%s", code, dispatched, stderr.String())
			}
		})
	}
}

func TestStackRuntimePreflightReportsInputErrorsBeforeDispatch(t *testing.T) {
	for _, test := range []struct{ name, contents, problem string }{
		{"malformed YAML", "version: \"1.0\"\nmachines: [\n", "cannot parse YAML"},
		{"invalid schema", "version: \"1.0\"\nmachines: {_node: {image: base, cpus: -1}}\n", "must be at least 0"},
		{"directory", "", "stack manifest must be a regular file"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := t.TempDir()
			if test.contents != "" {
				path = filepath.Join(path, "vm.yaml")
				if err := os.WriteFile(path, []byte(test.contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			command := New(&stdout, &stderr)
			command.executionMode = executionClient
			dispatched := false
			command.daemonDispatch = func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error) {
				dispatched = true
				return 0, nil
			}
			stateDirectory := filepath.Join(t.TempDir(), "state")
			if code := command.Run(t.Context(), []string{"--state-dir", stateDirectory, "stack", "up", "-f", path}); code != 1 || dispatched || !strings.Contains(stderr.String(), test.problem) {
				t.Fatalf("exit=%d dispatched=%v stderr=%s", code, dispatched, stderr.String())
			}
			if _, err := os.Stat(stateDirectory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("state was created before rejection: %v", err)
			}
		})
	}
}
