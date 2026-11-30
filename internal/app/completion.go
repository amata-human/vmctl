// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type CompleteMachines func(context.Context, CompletionRequest) (MachineCompletions, error)
type CompleteImages func(context.Context, CompletionRequest) (ImageCompletions, error)
type CompleteNetworks func(context.Context, CompletionRequest) (NetworkCompletions, error)

type CompletionRequest struct{}

type MachineCompletions struct {
	Machines []domain.Machine
}

type ImageCompletions struct {
	Images []domain.Image
}

type NetworkCompletions struct {
	Networks []domain.Network
}

type CompletionService struct {
	Machines CompleteMachines
	Images   CompleteImages
	Networks CompleteNetworks
}

type ListCompletionNetworks func(context.Context) ([]domain.Network, error)

type CompletionServiceConfig struct {
	ListMachines ListResolvedMachines
	ListImages   ListResolvedImages
	ListNetworks ListCompletionNetworks
}

func NewCompletionService(config CompletionServiceConfig) CompletionService {
	var machines CompleteMachines
	if config.ListMachines != nil {
		machines = func(ctx context.Context, _ CompletionRequest) (MachineCompletions, error) {
			values, err := config.ListMachines(ctx)
			return MachineCompletions{Machines: values}, err
		}
	}
	var images CompleteImages
	if config.ListImages != nil {
		images = func(ctx context.Context, _ CompletionRequest) (ImageCompletions, error) {
			values, err := config.ListImages(ctx)
			return ImageCompletions{Images: values}, err
		}
	}
	var networks CompleteNetworks
	if config.ListNetworks != nil {
		networks = func(ctx context.Context, _ CompletionRequest) (NetworkCompletions, error) {
			values, err := config.ListNetworks(ctx)
			return NetworkCompletions{Networks: values}, err
		}
	}
	return CompletionService{Machines: machines, Images: images, Networks: networks}
}
