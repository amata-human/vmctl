// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestCompletionServiceReturnsRawResourceSnapshots(t *testing.T) {
	service := NewCompletionService(CompletionServiceConfig{
		ListMachines: func(context.Context) ([]domain.Machine, error) {
			return []domain.Machine{{ID: "machine-id", Name: "node"}}, nil
		},
		ListImages: func(context.Context) ([]domain.Image, error) {
			return []domain.Image{{ID: "image-id", Tag: "demo/base"}}, nil
		},
		ListNetworks: func(context.Context) ([]domain.Network, error) {
			return []domain.Network{{ID: "network-id", Name: "data"}}, nil
		},
	})
	machines, err := service.Machines(t.Context(), CompletionRequest{})
	if err != nil || len(machines.Machines) != 1 || machines.Machines[0].Name != "node" {
		t.Fatalf("Machines() = %#v, %v", machines, err)
	}
	images, err := service.Images(t.Context(), CompletionRequest{})
	if err != nil || len(images.Images) != 1 || images.Images[0].Tag != "demo/base" {
		t.Fatalf("Images() = %#v, %v", images, err)
	}
	networks, err := service.Networks(t.Context(), CompletionRequest{})
	if err != nil || len(networks.Networks) != 1 || networks.Networks[0].Name != "data" {
		t.Fatalf("Networks() = %#v, %v", networks, err)
	}
}

func TestCompletionServicePreservesAbsentCapabilities(t *testing.T) {
	service := NewCompletionService(CompletionServiceConfig{})
	if service.Machines != nil || service.Images != nil || service.Networks != nil {
		t.Fatalf("CompletionService = %#v", service)
	}
}
