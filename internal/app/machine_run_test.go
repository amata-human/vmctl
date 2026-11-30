// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
)

func TestMachineRunOwnsCreationAndReadinessWorkflow(t *testing.T) {
	const machineID = "11111111-1111-4111-8111-111111111111"
	ready := &domain.ProbeSpec{Provider: "ssh", Timeout: domain.ProbeDuration(time.Second), Attempts: 1}
	var actions []string
	var creation lifecycle.CreationRequest
	service := NewMachineService(MachineServiceConfig{
		ResolveImage: func(_ context.Context, target string) (domain.Image, error) {
			actions = append(actions, "resolve image "+target)
			return domain.Image{ID: "image-id", Tag: target, Hash: "sha256:base", DiskPath: "/images/base.qcow2", Format: "qcow2", Arch: "amd64", CPUs: 2, MemoryMiB: 2048, Probes: &domain.ProbeRegistration{Version: domain.ProbeVersion, Readiness: ready}}, nil
		},
		ResolveNetwork: func(_ context.Context, target string) (domain.Network, error) {
			actions = append(actions, "resolve network "+target)
			return domain.Network{ID: "network-id", Name: target}, nil
		},

		CreateResolved: func(_ context.Context, request lifecycle.CreationRequest) (domain.Machine, error) {
			actions = append(actions, "create and start")
			creation = request
			request.Machine.State = domain.MachineRunning
			return request.Machine, nil
		},
		WaitReady: func(waitCtx, saveCtx context.Context, machine domain.Machine) error {
			actions = append(actions, "wait ready")
			if _, ok := waitCtx.Deadline(); !ok {
				t.Fatal("readiness context has no deadline")
			}
			if saveCtx != t.Context() {
				t.Fatal("observation context is not the invocation context")
			}
			if machine.ID != machineID {
				t.Fatalf("readiness machine = %#v", machine)
			}
			return nil
		},
		Emit: func(_ context.Context, event Event) error {
			actions = append(actions, "emit "+string(event.Kind)+" "+event.Machine)
			return nil
		},
		HostArchitecture: "amd64",
		NewID:            func() (string, error) { return machineID, nil },
		ManagedSSHPublicKey: func(context.Context) (string, error) {
			actions = append(actions, "resolve managed SSH key")
			return "ssh-ed25519 managed vm-managed\n", nil
		},
	})

	response, err := service.Run(t.Context(), RunMachineRequest{
		Name: "node", Image: "demo/base", Networks: []string{"default"},
		AllowEgress:  true,
		Publications: []domain.PortPublication{{Protocol: "tcp", HostPort: 8080, GuestPort: 80}},
		WaitReady:    true, ReadinessTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantActions := []string{"resolve image demo/base", "resolve network default", "resolve managed SSH key", "create and start", "emit machine-waiting node", "wait ready"}
	if !reflect.DeepEqual(actions, wantActions) {
		t.Fatalf("actions = %#v, want %#v", actions, wantActions)
	}
	if response.Machine.ID != machineID || response.Machine.State != domain.MachineRunning {
		t.Fatalf("response = %#v", response)
	}
	if !creation.Start || !creation.StartOptions.WaitForCloudInit || len(creation.Machine.Publications) != 1 {
		t.Fatalf("creation request = %#v", creation)
	}
	if creation.Machine.Env[guestenv.SSHAuthorizedKeyEnvironment] != "ssh-ed25519 managed vm-managed" {
		t.Fatalf("creation environment = %#v", creation.Machine.Env)
	}
}

func TestMachineRunRejectsDisabledReadinessBeforeCreation(t *testing.T) {
	created := false
	service := NewMachineService(MachineServiceConfig{
		ResolveImage: func(context.Context, string) (domain.Image, error) {
			return domain.Image{Tag: "demo/base", Arch: "amd64", CPUs: 1, MemoryMiB: 512}, nil
		},
		CreateResolved: func(context.Context, lifecycle.CreationRequest) (domain.Machine, error) {
			created = true
			return domain.Machine{}, nil
		},
		WaitReady: func(context.Context, context.Context, domain.Machine) error { return nil },
	})
	_, err := service.Run(t.Context(), RunMachineRequest{Name: "node", Image: "demo/base", WaitReady: true, ReadinessTimeout: time.Second})
	if err == nil || err.Error() != "machine cannot wait for a disabled readiness probe\n  machine: node\n  image: demo/base\n  hint: enable the readiness probe or omit '--wait-ready'" {
		t.Fatalf("Run() error = %v", err)
	}
	if created {
		t.Fatal("Run() created a machine without a readiness probe")
	}
}
