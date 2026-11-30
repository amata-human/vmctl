// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type ListVolumes func(context.Context, ListVolumesRequest) (ListVolumesResponse, error)
type InspectVolume func(context.Context, VolumeTargetRequest) (VolumeResponse, error)
type RemoveVolumes func(context.Context, RemoveVolumesRequest) (RemoveVolumesResponse, error)

type ListVolumesRequest struct{}
type VolumeTargetRequest struct{ Target string }
type RemoveVolumesRequest struct{ Targets []string }

type ListVolumesResponse struct{ Volumes []domain.Volume }
type VolumeResponse struct{ Volume domain.Volume }
type RemoveVolumesResponse struct{ Volumes []domain.Volume }

type VolumeService struct {
	List    ListVolumes
	Inspect InspectVolume
	Remove  RemoveVolumes
}

type ResolveVolume func(context.Context, string) (domain.Volume, error)
type ListResolvedVolumes func(context.Context) ([]domain.Volume, error)
type DestroyResolvedVolume func(context.Context, string) (domain.Volume, error)

type VolumeServiceConfig struct {
	ListResolved    ListResolvedVolumes
	Resolve         ResolveVolume
	DestroyResolved DestroyResolvedVolume
}

func NewVolumeService(config VolumeServiceConfig) VolumeService {
	service := VolumeService{}
	if config.ListResolved != nil {
		service.List = func(ctx context.Context, _ ListVolumesRequest) (ListVolumesResponse, error) {
			volumes, err := config.ListResolved(ctx)
			return ListVolumesResponse{Volumes: volumes}, err
		}
	}
	if config.Resolve != nil {
		service.Inspect = func(ctx context.Context, request VolumeTargetRequest) (VolumeResponse, error) {
			volume, err := config.Resolve(ctx, request.Target)
			return VolumeResponse{Volume: volume}, err
		}
	}
	if config.DestroyResolved != nil {
		service.Remove = func(ctx context.Context, request RemoveVolumesRequest) (RemoveVolumesResponse, error) {
			response := RemoveVolumesResponse{}
			for _, target := range request.Targets {
				volume, err := config.DestroyResolved(ctx, target)
				if err != nil {
					return response, err
				}
				response.Volumes = append(response.Volumes, volume)
			}
			return response, nil
		}
	}
	return service
}
