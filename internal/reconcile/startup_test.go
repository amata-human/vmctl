// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type startupRegistry struct {
	directories []string
	err         error
}

func (r startupRegistry) Directories() ([]string, error) { return r.directories, r.err }

func TestStartupServiceContinuesAcrossStateDirectoryFailures(t *testing.T) {
	cause := errors.New("state is unavailable")
	var opened []string
	service := StartupService{
		Registry: startupRegistry{directories: []string{"/state/a", "/state/b"}},
		Open: func(directory string, _ vmdconfig.VMDConfig) (StartupRuntime, error) {
			opened = append(opened, directory)
			if directory == "/state/a" {
				return StartupRuntime{}, cause
			}
			return StartupRuntime{Reconcile: func(context.Context) error { return nil }, Close: func() error { return nil }}, nil
		},
	}
	report, err := service.Reconcile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(opened) != 2 || report.Directories != 2 || report.Reconciled != 1 || len(report.Warnings) != 1 || !errors.Is(report.Warnings[0], cause) {
		t.Fatalf("opened = %#v, report = %#v", opened, report)
	}
}

func TestStartupServiceReturnsRegistryFailure(t *testing.T) {
	cause := errors.New("registry is corrupt")
	service := StartupService{Registry: startupRegistry{err: cause}, Open: func(string, vmdconfig.VMDConfig) (StartupRuntime, error) { return StartupRuntime{}, nil }}
	_, err := service.Reconcile(t.Context())
	if !errors.Is(err, cause) {
		t.Fatalf("Reconcile() error = %v", err)
	}
}

type configuredStartupRegistry struct {
	startupRegistry
	configuration vmdconfig.VMDConfig
	err           error
}

func (r configuredStartupRegistry) Configuration(string) (vmdconfig.VMDConfig, error) {
	return r.configuration, r.err
}

func TestStartupSchedulerQueuesRegisteredDirectoriesWithoutOpeningThem(t *testing.T) {
	config := vmdconfig.Default()
	config.ReconciliationTimeout = 47 * time.Millisecond
	var directories []string
	var configurations []vmdconfig.VMDConfig
	scheduler := StartupScheduler{
		Registry: configuredStartupRegistry{
			startupRegistry: startupRegistry{directories: []string{"/state/a", "/state/b"}},
			configuration:   config,
		},
		Request: func(directory string, received vmdconfig.VMDConfig) {
			directories = append(directories, directory)
			configurations = append(configurations, received)
		},
	}
	report, err := scheduler.Schedule(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Directories != 2 || report.Scheduled != 2 || len(report.Warnings) != 0 {
		t.Fatalf("Schedule() report = %#v", report)
	}
	if len(directories) != 2 || directories[0] != "/state/a" || directories[1] != "/state/b" {
		t.Fatalf("scheduled directories = %#v", directories)
	}
	if len(configurations) != 2 || configurations[0] != config || configurations[1] != config {
		t.Fatalf("scheduled configurations = %#v", configurations)
	}
}

func TestStartupSchedulerReportsConfigurationFailureWithoutBlockingOtherDirectories(t *testing.T) {
	cause := errors.New("configuration is corrupt")
	scheduled := 0
	scheduler := StartupScheduler{
		Registry: configuredStartupRegistry{
			startupRegistry: startupRegistry{directories: []string{"/state/a"}},
			err:             cause,
		},
		Request: func(string, vmdconfig.VMDConfig) { scheduled++ },
	}
	report, err := scheduler.Schedule(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if scheduled != 0 || report.Directories != 1 || report.Scheduled != 0 || len(report.Warnings) != 1 || !errors.Is(report.Warnings[0], cause) {
		t.Fatalf("scheduled = %d, report = %#v", scheduled, report)
	}
}

func TestStartupServiceUsesRegisteredDirectoryTimeout(t *testing.T) {
	config := vmdconfig.Default()
	config.StartupReconciliationTimeout = 47 * time.Millisecond
	var remaining time.Duration
	service := StartupService{
		Registry: configuredStartupRegistry{
			startupRegistry: startupRegistry{directories: []string{"/state/project"}},
			configuration:   config,
		},
		PerDirectoryTimeout: time.Hour,
		Open: func(_ string, received vmdconfig.VMDConfig) (StartupRuntime, error) {
			if received != config {
				t.Fatalf("startup runtime configuration = %#v, want %#v", received, config)
			}
			return StartupRuntime{Reconcile: func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("startup reconciliation context has no deadline")
				}
				remaining = time.Until(deadline)
				return nil
			}}, nil
		},
	}
	if _, err := service.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if remaining <= 0 || remaining > config.StartupReconciliationTimeout {
		t.Fatalf("startup reconciliation deadline remaining = %s, want at most %s", remaining, config.StartupReconciliationTimeout)
	}
}
