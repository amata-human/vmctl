// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/vmd"
)

type InstallDaemonRequest struct{}

type InstallDaemonResponse struct {
	Result vmd.SetupResult
}

type InstallDaemon func(context.Context, InstallDaemonRequest) (InstallDaemonResponse, error)

type UninstallDaemonRequest struct{}

type UninstallDaemonResponse struct {
	Result vmd.UninstallResult
}

type UninstallDaemon func(context.Context, UninstallDaemonRequest) (UninstallDaemonResponse, error)

type ServeDaemonRequest struct{}
type ServeDaemonResponse struct{}

type ServeDaemon func(context.Context, ServeDaemonRequest) (ServeDaemonResponse, error)

type DaemonService struct {
	Install       InstallDaemon
	Uninstall     UninstallDaemon
	Serve         ServeDaemon
	ServeCommands ServeDaemon
}

type InstallDaemonResolved func(context.Context) (vmd.SetupResult, error)
type UninstallDaemonResolved func(context.Context) (vmd.UninstallResult, error)
type ServeDaemonResolved func(context.Context) error

type DaemonServiceConfig struct {
	InstallResolved       InstallDaemonResolved
	UninstallResolved     UninstallDaemonResolved
	ServeResolved         ServeDaemonResolved
	ServeCommandsResolved ServeDaemonResolved
}

func NewDaemonService(config DaemonServiceConfig) DaemonService {
	var install InstallDaemon
	if config.InstallResolved != nil {
		install = func(ctx context.Context, _ InstallDaemonRequest) (InstallDaemonResponse, error) {
			result, err := config.InstallResolved(ctx)
			return InstallDaemonResponse{Result: result}, err
		}
	}
	var uninstall UninstallDaemon
	if config.UninstallResolved != nil {
		uninstall = func(ctx context.Context, _ UninstallDaemonRequest) (UninstallDaemonResponse, error) {
			result, err := config.UninstallResolved(ctx)
			return UninstallDaemonResponse{Result: result}, err
		}
	}
	return DaemonService{
		Install: install, Uninstall: uninstall,
		Serve:         daemonServeOperation(config.ServeResolved),
		ServeCommands: daemonServeOperation(config.ServeCommandsResolved),
	}
}

func daemonServeOperation(resolved ServeDaemonResolved) ServeDaemon {
	if resolved == nil {
		return nil
	}
	return func(ctx context.Context, _ ServeDaemonRequest) (ServeDaemonResponse, error) {
		return ServeDaemonResponse{}, resolved(ctx)
	}
}
