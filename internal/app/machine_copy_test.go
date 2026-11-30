// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"testing"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinecopy"
)

func TestMachineCopyResolvesRunningMachine(t *testing.T) {
	machine := domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning}
	var receivedMachine domain.Machine
	var receivedRequest machinecopy.Request
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(context.Context, string) (domain.Machine, error) { return machine, nil },
		CopyFilesResolved: func(_ context.Context, resolved domain.Machine, request machinecopy.Request) error {
			receivedMachine, receivedRequest = resolved, request
			return nil
		},
	})
	request := CopyMachineFilesRequest{
		Target: "node", LocalPath: "/work/input", GuestPath: "/tmp/output", Direction: toolscp.ToMachine,
	}
	if err := service.CopyFiles(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if receivedMachine.ID != machine.ID || receivedRequest.LocalPath != request.LocalPath || receivedRequest.GuestPath != request.GuestPath || receivedRequest.Direction != request.Direction {
		t.Fatalf("resolved copy = %#v, %#v", receivedMachine, receivedRequest)
	}
}

func TestMachineCopyRejectsStoppedMachineBeforeTransfer(t *testing.T) {
	called := false
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(context.Context, string) (domain.Machine, error) {
			return domain.Machine{Name: "node", State: domain.MachineStopped}, nil
		},
		CopyFilesResolved: func(context.Context, domain.Machine, machinecopy.Request) error {
			called = true
			return nil
		},
	})
	err := service.CopyFiles(t.Context(), CopyMachineFilesRequest{
		Target: "node", LocalPath: "/work/input", GuestPath: "/tmp/output", Direction: toolscp.ToMachine,
	})
	const want = "machine file copy is unavailable\n  machine: node\n  current state: stopped\n  required state: running\n  hint: run 'vm start node' first"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if called {
		t.Fatal("stopped machine invoked copy transfer")
	}
}
