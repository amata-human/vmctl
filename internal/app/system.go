// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type PruneSystemRequest struct {
	All bool
}

type PruneSystemResponse struct {
	Images         []domain.Image
	FailureBundles []string
}

type SystemService struct {
	Prune func(context.Context, PruneSystemRequest) (PruneSystemResponse, error)
}

type SystemServiceConfig struct {
	VMDConfig vmdconfig.VMDConfig

	PruneImages         func(context.Context, bool) ([]domain.Image, error)
	PruneFailureBundles func(context.Context) ([]string, error)
}

func NewSystemService(config SystemServiceConfig) SystemService {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	return SystemService{Prune: func(ctx context.Context, request PruneSystemRequest) (PruneSystemResponse, error) {
		var response PruneSystemResponse
		if config.PruneImages == nil || config.PruneFailureBundles == nil {
			return response, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "system prune capability is unavailable"}
		}
		if err := ctx.Err(); err != nil {
			return response, err
		}
		var err error
		response.Images, err = config.PruneImages(ctx, request.All)
		if err != nil {
			return response, err
		}
		if err := ctx.Err(); err != nil {
			return response, err
		}
		response.FailureBundles, err = config.PruneFailureBundles(ctx)
		return response, err
	}}
}
