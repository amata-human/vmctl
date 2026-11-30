// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/host"
)

func TestHostServiceTranslatesTypedRequestsAndPartialInspection(t *testing.T) {
	var dependencies HostDependenciesRequest
	var setup HostSetupRequest
	wantErr := errors.New("host is not ready")
	service := NewHostService(HostServiceConfig{
		DependenciesResolved: func(_ context.Context, install, buildTools, nativeDevices, acceptAll bool) error {
			dependencies = HostDependenciesRequest{Install: install, BuildTools: buildTools, NativeDevices: nativeDevices, AcceptAll: acceptAll}
			return nil
		},
		SetupResolved: func(_ context.Context, options host.SetupOptions) error {
			setup = HostSetupRequest{
				Apply: options.Apply, Development: options.Development,
				SkipDeps: options.SkipDeps, UserID: options.UserID, NativeDevices: options.NativeDevices, AcceptAll: options.AcceptAll,
			}
			return nil
		},
		InspectResolved: func(context.Context) (host.ReadinessReport, error) {
			return host.ReadinessReport{Checks: []host.Check{{
				Name: "vsock", Required: true, Detail: "/dev/vhost-vsock is unavailable",
			}}}, wantErr
		},
	})
	wantDependencies := HostDependenciesRequest{Install: true, BuildTools: true, NativeDevices: true, AcceptAll: true}
	if _, err := service.Dependencies(t.Context(), wantDependencies); err != nil {
		t.Fatal(err)
	}
	wantSetup := HostSetupRequest{Apply: true, Development: true, SkipDeps: true, UserID: 1234, NativeDevices: true, AcceptAll: true}
	if _, err := service.Setup(t.Context(), wantSetup); err != nil {
		t.Fatal(err)
	}
	if dependencies != wantDependencies || setup != wantSetup {
		t.Fatalf("requests = %#v, %#v", dependencies, setup)
	}
	response, err := service.Inspect(t.Context(), InspectHostRequest{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Inspect() error = %v", err)
	}
	wantChecks := []HostCheck{{Name: "vsock", Required: true, Detail: "/dev/vhost-vsock is unavailable"}}
	if response.Ready || !reflect.DeepEqual(response.Checks, wantChecks) {
		t.Fatalf("Inspect() = %#v", response)
	}
}

func TestHostServicePreservesAbsentCapabilities(t *testing.T) {
	service := NewHostService(HostServiceConfig{})
	if service.Dependencies != nil || service.Setup != nil || service.Inspect != nil {
		t.Fatalf("HostService = %#v", service)
	}
}
