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
	"github.com/NVIDIA/vmctl/internal/machinespec"
)

func TestMachineCreationSeedsInitialNetworkBootRequest(t *testing.T) {
	for _, networkBoot := range []bool{false, true} {
		machine := machineFromResolvedSpec(machinespec.ResolvedMachineSpec{
			BootOnceNetwork: networkBoot,
		}, time.Time{})
		if testPendingNetwork(machine) != networkBoot {
			t.Errorf("image network boot %t: pending request = %t", networkBoot, testPendingNetwork(machine))
		}
		if machine.BootOnceNetwork != networkBoot {
			t.Errorf("image network boot %t: resolved image intent changed to %t", networkBoot, machine.BootOnceNetwork)
		}
	}
}

func TestMachineServiceCreateResolvesUserIntent(t *testing.T) {
	fixedTime := time.Date(2026, time.August, 23, 12, 30, 0, 0, time.UTC)
	const machineID = "11111111-1111-4111-8111-111111111111"
	var actions []string
	var received lifecycle.CreationRequest
	service := NewMachineService(MachineServiceConfig{
		ResolveImage: func(_ context.Context, target string) (domain.Image, error) {
			actions = append(actions, "resolve image "+target)
			return domain.Image{ID: "image-id", Tag: "base", Hash: "sha256:base", Arch: "aarch64", CPUs: 4, MemoryMiB: 4096}, nil
		},
		ResolveNetwork: func(_ context.Context, target string) (domain.Network, error) {
			actions = append(actions, "resolve network "+target)
			return domain.Network{ID: target + "-id", Name: target}, nil
		},

		CreateResolved: func(_ context.Context, request lifecycle.CreationRequest) (domain.Machine, error) {
			actions = append(actions, "create")
			received = request
			return request.Machine, nil
		},
		HostArchitecture: "amd64",
		NewID:            func() (string, error) { return machineID, nil },
		Now:              func() time.Time { return fixedTime },
		ManagedSSHPublicKey: func(context.Context) (string, error) {
			actions = append(actions, "resolve managed SSH key")
			return "ssh-ed25519 managed vm-managed\n", nil
		},
	})

	response, err := service.Create(t.Context(), CreateMachineRequest{
		Name: "node", Image: "base", Architecture: "aarch64", CPUs: 6, MemoryMiB: 8192,
		Networks:    []string{"admin", "data"},
		NetworkIPs:  []MachineNetworkValue{{Network: "data", Value: "10.81.0.11/24"}},
		NetworkMACs: []MachineNetworkValue{{Network: "admin", Value: "02-00-00-00-80-11"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := actions, []string{"resolve image base", "resolve network admin", "resolve network data", "resolve managed SSH key", "create"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("actions = %#v, want %#v", got, want)
	}
	machine := response.Machine
	if machine.ID != machineID || machine.Name != "node" || machine.Arch != "aarch64" || machine.CPUs != 6 || machine.MemoryMiB != 8192 {
		t.Fatalf("resolved machine = %#v", machine)
	}
	if machine.BackingImageID != "image-id" || machine.BackingImageHash != "sha256:base" || received.Image == nil || received.Image.Tag != "base" {
		t.Fatalf("resolved image = machine %#v, request %#v", machine, received.Image)
	}
	if !machine.CreatedAt.Equal(fixedTime) || len(machine.NICs) != 2 {
		t.Fatalf("creation metadata = %#v", machine)
	}
	if machine.NICs[0].NetworkName != "admin" || machine.NICs[0].MAC != "02:00:00:00:80:11" || machine.NICs[1].IP != "10.81.0.11/24" {
		t.Fatalf("resolved NICs = %#v", machine.NICs)
	}
	if machine.Env[guestenv.SSHAuthorizedKeyEnvironment] != "ssh-ed25519 managed vm-managed" ||
		received.Machine.Env[guestenv.SSHAuthorizedKeyEnvironment] != "ssh-ed25519 managed vm-managed" {
		t.Fatalf("managed SSH environment = response %#v, request %#v", machine.Env, received.Machine.Env)
	}
}

func TestMachineServiceCreateRejectsUnqualifiedNetworkValue(t *testing.T) {
	service := NewMachineService(MachineServiceConfig{
		ResolveNetwork: func(_ context.Context, target string) (domain.Network, error) {
			return domain.Network{ID: target + "-id", Name: target}, nil
		},
		NewID: func() (string, error) { return "11111111-1111-4111-8111-111111111111", nil },
	})
	_, err := service.Create(t.Context(), CreateMachineRequest{
		Name: "node", Networks: []string{"admin"},
		NetworkIPs: []MachineNetworkValue{{Value: "10.80.0.11/24"}},
	})
	if err == nil {
		t.Fatal("Create() error = nil")
	}
	want := "IP address does not identify a network\n  received IP: 10.80.0.11/24\n  attached networks: admin\n  hint: use '--ip <network>:<CIDR>'"
	if err.Error() != want {
		t.Fatalf("Create() error = %q, want %q", err, want)
	}
}
