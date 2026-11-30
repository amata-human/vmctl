// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/host"
)

type HostDependenciesRequest struct {
	Install       bool
	BuildTools    bool
	NativeDevices bool
	AcceptAll     bool
}

type HostDependenciesResponse struct{}

type ConfigureHostDependencies func(context.Context, HostDependenciesRequest) (HostDependenciesResponse, error)

type HostSetupRequest struct {
	Apply         bool
	Development   bool
	SkipDeps      bool
	BuildTools    bool
	NativeDevices bool
	DeviceBuilds  bool
	AcceptAll     bool
	UserID        int
}

type HostSetupResponse struct{}

type SetupHost func(context.Context, HostSetupRequest) (HostSetupResponse, error)

type InspectHostRequest struct{}

type HostCheck struct {
	Name     string
	Required bool
	OK       bool
	Detail   string
}

type InspectHostResponse struct {
	Checks []HostCheck
	Ready  bool
}

type InspectHost func(context.Context, InspectHostRequest) (InspectHostResponse, error)

type HostService struct {
	BuildQEMU    func(context.Context, string) (string, error)
	UseQEMU      func(context.Context, string, string) (string, error)
	Dependencies ConfigureHostDependencies
	Setup        SetupHost
	Inspect      InspectHost
}

type RunHostDependencies func(context.Context, bool, bool, bool, bool) error
type RunHostSetup func(context.Context, host.SetupOptions) error
type RunHostInspection func(context.Context) (host.ReadinessReport, error)

type HostServiceConfig struct {
	BuildQEMU            func(context.Context, string) (string, error)
	UseQEMU              func(context.Context, string, string) (string, error)
	DependenciesResolved RunHostDependencies
	SetupResolved        RunHostSetup
	InspectResolved      RunHostInspection
}

func NewHostService(config HostServiceConfig) HostService {
	var dependencies ConfigureHostDependencies
	if config.DependenciesResolved != nil {
		dependencies = func(ctx context.Context, request HostDependenciesRequest) (HostDependenciesResponse, error) {
			return HostDependenciesResponse{}, config.DependenciesResolved(ctx, request.Install, request.BuildTools, request.NativeDevices, request.AcceptAll)
		}
	}
	var setup SetupHost
	if config.SetupResolved != nil {
		setup = func(ctx context.Context, request HostSetupRequest) (HostSetupResponse, error) {
			options := host.SetupOptions{
				Apply: request.Apply, Development: request.Development,
				SkipDeps: request.SkipDeps, BuildTools: request.BuildTools, UserID: request.UserID, NativeDevices: request.NativeDevices,
				DeviceBuilds: request.DeviceBuilds, AcceptAll: request.AcceptAll,
			}
			return HostSetupResponse{}, config.SetupResolved(ctx, options)
		}
	}
	var inspect InspectHost
	if config.InspectResolved != nil {
		inspect = func(ctx context.Context, _ InspectHostRequest) (InspectHostResponse, error) {
			report, err := config.InspectResolved(ctx)
			response := InspectHostResponse{Ready: report.Ready, Checks: make([]HostCheck, 0, len(report.Checks))}
			for _, check := range report.Checks {
				response.Checks = append(response.Checks, HostCheck{
					Name: check.Name, Required: check.Required, OK: check.OK, Detail: check.Detail,
				})
			}
			return response, err
		}
	}
	return HostService{BuildQEMU: config.BuildQEMU, UseQEMU: config.UseQEMU, Dependencies: dependencies, Setup: setup, Inspect: inspect}
}
