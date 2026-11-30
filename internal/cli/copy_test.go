// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	scpdry "github.com/NVIDIA/vmctl/internal/clients/scp/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestCopyUsesDockerStyleLocalToMachineShape(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = stateWithCopyMachine(t, domain.MachineRunning)
	c.Reconciler = nil
	c.workingDirectory = filepath.Join(t.TempDir(), "request-work")
	scp := scpdry.New()
	c.CopySCP = scp

	if code := c.Run(t.Context(), []string{"cp", "./payload", "node:tmp/payload"}); code != 0 {
		t.Fatalf("copy code = %d, stderr = %q", code, stderr.String())
	}
	requests := scp.Requests()
	if len(requests) != 1 {
		t.Fatalf("SCP requests = %#v", requests)
	}
	request := requests[0]
	if request.Direction != toolscp.ToMachine || request.MachineID != "aa000000-0000-4000-8000-000000000000" || request.User != "ubuntu" || request.GuestPath != "tmp/payload" {
		t.Fatalf("SCP request = %#v", request)
	}
	if want := filepath.Join(c.workingDirectory, "payload"); request.LocalPath != want {
		t.Fatalf("local path = %q, want %q", request.LocalPath, want)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("copy output = stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

func TestCopyUsesDockerStyleMachineToLocalShape(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = stateWithCopyMachine(t, domain.MachineRunning)
	c.Reconciler = nil
	c.workingDirectory = t.TempDir()
	scp := scpdry.New()
	c.CopySCP = scp

	if code := c.Run(t.Context(), []string{"cp", "node:/var/log/.", "./logs/."}); code != 0 {
		t.Fatalf("copy code = %d, stderr = %q", code, stderr.String())
	}
	requests := scp.Requests()
	if len(requests) != 1 {
		t.Fatalf("SCP requests = %#v", requests)
	}
	request := requests[0]
	if request.Direction != toolscp.FromMachine || request.GuestPath != "/var/log/." {
		t.Fatalf("SCP request = %#v", request)
	}
	if want := filepath.Join(c.workingDirectory, "logs") + string(filepath.Separator) + "."; request.LocalPath != want {
		t.Fatalf("local path = %q, want %q", request.LocalPath, want)
	}
}

func TestCopyRejectsUnsupportedEndpointShapesBeforeTransfer(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{name: "missing destination", args: []string{"cp", "node:/tmp/source"}, want: "copy source and destination are required"},
		{name: "two local paths", args: []string{"cp", "./source", "./destination"}, want: "copy requires one machine path"},
		{name: "two machine paths", args: []string{"cp", "one:/source", "two:/destination"}, want: "copying between machines is not supported"},
		{name: "stdin", args: []string{"cp", "-", "node:/destination"}, want: "standard-stream copy is not supported"},
		{name: "stdout", args: []string{"cp", "node:/source", "-"}, want: "standard-stream copy is not supported"},
		{name: "empty guest path", args: []string{"cp", "./source", "node:"}, want: "machine copy path is incomplete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Store = stateWithCopyMachine(t, domain.MachineRunning)
			c.Reconciler = nil
			scp := scpdry.New()
			c.CopySCP = scp
			if code := c.Run(t.Context(), test.args); code != 2 {
				t.Fatalf("copy code = %d, want 2; stderr = %q", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), test.want)
			}
			if len(scp.Requests()) != 0 {
				t.Fatalf("invalid copy invoked SCP: %#v", scp.Requests())
			}
		})
	}
}

func TestCopyTreatsExplicitColonPathAsLocal(t *testing.T) {
	endpoint := splitCopyEndpoint("./file:name.txt")
	if endpoint.remote || endpoint.path != "./file:name.txt" {
		t.Fatalf("explicit relative endpoint = %#v", endpoint)
	}
	endpoint = splitCopyEndpoint("/tmp/file:name.txt")
	if endpoint.remote || endpoint.path != "/tmp/file:name.txt" {
		t.Fatalf("absolute endpoint = %#v", endpoint)
	}
	endpoint = splitCopyEndpoint("node:tmp/file")
	if !endpoint.remote || endpoint.machine != "node" || endpoint.path != "tmp/file" {
		t.Fatalf("machine endpoint = %#v", endpoint)
	}
}

func TestCopyRejectsStoppedMachine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = stateWithCopyMachine(t, domain.MachineStopped)
	c.Reconciler = nil
	scp := scpdry.New()
	c.CopySCP = scp
	if code := c.Run(t.Context(), []string{"cp", "./payload", "node:/tmp/payload"}); code != 1 {
		t.Fatalf("copy code = %d, want 1; stderr = %q", code, stderr.String())
	}
	if want := "machine file copy is unavailable\n  machine: node\n  current state: stopped\n  required state: running\n  hint: run 'vm start node' first"; !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if len(scp.Requests()) != 0 {
		t.Fatal("stopped machine invoked SCP")
	}
}

func TestCopyReturnsSCPExitStatusWithoutDuplicateDiagnostic(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = stateWithCopyMachine(t, domain.MachineRunning)
	c.Reconciler = nil
	scp := scpdry.New()
	scp.SetError(&toolscp.ExitError{Code: 23, Cause: errors.New("transfer failed")})
	c.CopySCP = scp
	if code := c.Run(t.Context(), []string{"cp", "./payload", "node:/tmp/payload"}); code != 23 {
		t.Fatalf("copy code = %d, want 23; stderr = %q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("SCP exit was rendered twice: %q", stderr.String())
	}
}

func stateWithCopyMachine(t *testing.T, machineState domain.MachineState) *state.Store {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() { closeTestStore(t, store) })
	if err := store.Add(t.Context(), domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "node",
		State: machineState, VsockCID: 42, SSHUser: "ubuntu",
	}); err != nil {
		t.Fatal(err)
	}
	return store
}
