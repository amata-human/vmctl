// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"testing"

	"github.com/NVIDIA/vmctl/internal/vmd"
)

func TestDaemonServiceDispatchesNamedOperations(t *testing.T) {
	var operations []string
	wantInstall := vmd.SetupResult{UnitPath: "/config/vm-daemon.service"}
	wantUninstall := vmd.UninstallResult{UnitPath: wantInstall.UnitPath, Removed: true}
	service := NewDaemonService(DaemonServiceConfig{
		InstallResolved: func(context.Context) (vmd.SetupResult, error) {
			operations = append(operations, "install")
			return wantInstall, nil
		},
		UninstallResolved: func(context.Context) (vmd.UninstallResult, error) {
			operations = append(operations, "uninstall")
			return wantUninstall, nil
		},
		ServeResolved: func(context.Context) error {
			operations = append(operations, "serve")
			return nil
		},
		ServeCommandsResolved: func(context.Context) error {
			operations = append(operations, "serve-commands")
			return nil
		},
	})
	installed, err := service.Install(t.Context(), InstallDaemonRequest{})
	if err != nil || installed.Result != wantInstall {
		t.Fatalf("Install() = %#v, %v", installed, err)
	}
	uninstalled, err := service.Uninstall(t.Context(), UninstallDaemonRequest{})
	if err != nil || uninstalled.Result != wantUninstall {
		t.Fatalf("Uninstall() = %#v, %v", uninstalled, err)
	}
	if _, err := service.Serve(t.Context(), ServeDaemonRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ServeCommands(t.Context(), ServeDaemonRequest{}); err != nil {
		t.Fatal(err)
	}
	wantOperations := []string{"install", "uninstall", "serve", "serve-commands"}
	if len(operations) != len(wantOperations) {
		t.Fatalf("operations = %#v", operations)
	}
	for index := range operations {
		if operations[index] != wantOperations[index] {
			t.Fatalf("operations = %#v", operations)
		}
	}
}

func TestDaemonServicePreservesAbsentCapabilities(t *testing.T) {
	service := NewDaemonService(DaemonServiceConfig{})
	if service.Install != nil || service.Uninstall != nil || service.Serve != nil || service.ServeCommands != nil {
		t.Fatalf("DaemonService = %#v", service)
	}
}
