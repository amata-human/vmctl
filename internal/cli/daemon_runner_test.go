// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestRunDaemonCommandBuildsRequestScopedCLI(t *testing.T) {
	stateDirectory := t.TempDir()
	workingDirectory := t.TempDir()
	config := vmdconfig.Default()
	config.DefaultImageRegistry = "registry.example.com"
	config.Compression.Level = "better"
	config.Compression.Workers = 2
	config.Compression.ParallelBlocks = false
	environment := []string{"PATH=/request/bin", "STACK_VALUE=from-request"}
	var received app.Scope
	var closes atomic.Int32
	factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		received = scope
		return app.Runtime{
			StateDir: scope.StateDir, VMDConfig: scope.VMDConfig,
			Machines: app.MachineService{List: func(context.Context, app.ListMachinesRequest) (app.ListMachinesResponse, error) {
				return app.ListMachinesResponse{}, nil
			}},
			Close: func() error { closes.Add(1); return nil },
		}, nil
	}
	var stdout, stderr bytes.Buffer
	code, err := RunDaemonCommand(t.Context(), factory, vmd.CommandInvocation{
		Arguments: []string{"ps"}, Directory: workingDirectory, Environment: environment,
		StateDir: stateDirectory, Configuration: config,
		Stdin: bytes.NewReader(nil), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil || code != 0 {
		t.Fatalf("RunDaemonCommand() = exit %d, %v; stderr = %q", code, err, stderr.String())
	}
	if received.StateDir != stateDirectory || received.WorkingDir != workingDirectory {
		t.Fatalf("runtime scope directories = state %q, working %q", received.StateDir, received.WorkingDir)
	}
	if received.VMDConfig != config {
		t.Fatalf("runtime config = %#v, want %#v", received.VMDConfig, config)
	}
	if !received.DaemonRequest {
		t.Fatal("runtime scope did not identify the daemon request")
	}
	if len(received.Environment) != 2 || received.Environment[1] != environment[1] {
		t.Fatalf("runtime environment = %#v, want %#v", received.Environment, environment)
	}
	if closes.Load() != 1 {
		t.Fatalf("runtime closes = %d, want 1", closes.Load())
	}
}

func TestDaemonStackCommandsResolveManifestFromClientDirectory(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "lab.yaml")
	reference := "nvcr.io/acme/devices/simple:1.0.0"
	if err := os.WriteFile(path, []byte("version: \"0.5\"\nname: lab\ndevices:\n  simple0:\n    image: "+reference+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"lab.yaml", path} {
		t.Run(file, func(t *testing.T) {
			var request app.StackBuildRequest
			factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{Build: func(_ context.Context, r app.StackBuildRequest) (app.StackBuildResponse, error) {
					request = r
					return app.StackBuildResponse{}, nil
				}}, Close: func() error { return nil }}, nil
			}
			var stdout, stderr bytes.Buffer
			code, err := RunDaemonCommand(t.Context(), factory, vmd.CommandInvocation{
				Arguments: []string{"stack", "build", "-f", file}, Directory: directory,
				StateDir: t.TempDir(), Configuration: vmdconfig.Default(),
				Stdin: bytes.NewReader(nil), Stdout: &stdout, Stderr: &stderr,
			})
			if err != nil || code != 0 {
				t.Fatalf("stack build: exit=%d err=%v stderr=%s", code, err, stderr.String())
			}
			if request.Config.Source != path || request.Config.Devices["simple0"].Image != reference {
				t.Fatal("stack build used a different manifest")
			}
		})
	}
}
