// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestMachineNetworkAttachResolvesAndNormalizesIntent(t *testing.T) {
	var actions []string
	var received domain.MachineNIC
	service := NewMachineService(MachineServiceConfig{

		ResolveNetwork: func(_ context.Context, target string) (domain.Network, error) {
			actions = append(actions, "resolve network "+target)
			return domain.Network{ID: "network-id", Name: "data"}, nil
		},
		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			actions = append(actions, "resolve machine "+target)
			return domain.Machine{ID: "machine-id", Name: "node"}, nil
		},
		AttachNetworkResolved: func(ctx context.Context, target string, nic domain.MachineNIC) (domain.Machine, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("attach context has no deadline")
			}
			actions = append(actions, "attach "+target)
			received = nic
			return domain.Machine{ID: target, Name: "node", NICs: []domain.MachineNIC{nic}}, nil
		},
	})
	response, err := service.AttachNetwork(t.Context(), AttachMachineNetworkRequest{
		Network: "data", Target: "node", IP: "10.81.0.11/24", MAC: "02-00-00-00-80-11",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.ID != "machine-id" || received.NetworkID != "network-id" || received.IP != "10.81.0.11/24" || received.MAC != "02:00:00:00:80:11" {
		t.Fatalf("response/NIC = %#v/%#v", response, received)
	}
	wantActions := []string{"resolve network data", "resolve machine node", "attach machine-id"}
	if !reflect.DeepEqual(actions, wantActions) {
		t.Fatalf("actions = %#v, want %#v", actions, wantActions)
	}
}

func TestMachineNetworkDetachSetsLinkWithoutRestartConfirmation(t *testing.T) {
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		ResolveNetwork: func(_ context.Context, target string) (domain.Network, error) {
			actions = append(actions, "resolve network "+target)
			return domain.Network{ID: "network-id", Name: "data"}, nil
		},
		DetachNetworkResolved: func(ctx context.Context, target, networkID string) (domain.Machine, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("detach context has no deadline")
			}
			actions = append(actions, "detach "+target+" "+networkID)
			return domain.Machine{ID: "machine-id", Name: "node"}, nil
		},
	})
	if _, err := service.DetachNetwork(t.Context(), DetachMachineNetworkRequest{Network: "data", Target: "node"}); err != nil {
		t.Fatal(err)
	}
	wantActions := []string{
		"resolve network data", "detach node network-id",
	}
	if !reflect.DeepEqual(actions, wantActions) {
		t.Fatalf("actions = %#v, want %#v", actions, wantActions)
	}
}
