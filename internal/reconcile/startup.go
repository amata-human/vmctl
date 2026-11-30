// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type StateDirectoryRegistry interface {
	Directories() ([]string, error)
}

type StateDirectoryConfigurationRegistry interface {
	Configuration(string) (vmdconfig.VMDConfig, error)
}

type StartupRuntime struct {
	Reconcile        func(context.Context) error
	ReconcileMachine func(context.Context, string) error
	Close            func() error
}

type StartupRuntimeFactory func(string, vmdconfig.VMDConfig) (StartupRuntime, error)

type StartupReport struct {
	Directories int
	Reconciled  int
	Warnings    []error
}

type StartupScheduleReport struct {
	Directories int
	Scheduled   int
	Warnings    []error
}

// StartupScheduler reads the registered state inventory and requests
// background reconciliation without opening a state database itself.
type StartupScheduler struct {
	Registry StateDirectoryRegistry
	Request  func(string, vmdconfig.VMDConfig)
}

func (s StartupScheduler) Schedule(ctx context.Context) (StartupScheduleReport, error) {
	if s.Registry == nil {
		return StartupScheduleReport{}, errors.New("startup state directory registry is unavailable")
	}
	if s.Request == nil {
		return StartupScheduleReport{}, errors.New("background reconciliation requester is unavailable")
	}
	directories, err := s.Registry.Directories()
	if err != nil {
		return StartupScheduleReport{}, fmt.Errorf("read startup state directory registry: %w", err)
	}
	report := StartupScheduleReport{Directories: len(directories)}
	for _, directory := range directories {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		config := vmdconfig.Default()
		if registry, ok := s.Registry.(StateDirectoryConfigurationRegistry); ok {
			registered, configErr := registry.Configuration(directory)
			if configErr != nil {
				report.Warnings = append(report.Warnings, fmt.Errorf("read configuration for startup state directory %s: %w", directory, configErr))
				continue
			}
			config = registered
		}
		s.Request(directory, config)
		report.Scheduled++
	}
	return report, nil
}

// StartupService reconciles every state directory previously registered with
// the daemon. A failure in one directory is recoverable and cannot prevent the
// daemon from serving unrelated state directories.
type StartupService struct {
	Registry            StateDirectoryRegistry
	Open                StartupRuntimeFactory
	PerDirectoryTimeout time.Duration
}

func (s StartupService) Reconcile(ctx context.Context) (StartupReport, error) {
	if s.Registry == nil {
		return StartupReport{}, errors.New("startup state directory registry is unavailable")
	}
	if s.Open == nil {
		return StartupReport{}, errors.New("startup runtime factory is unavailable")
	}
	directories, err := s.Registry.Directories()
	if err != nil {
		return StartupReport{}, fmt.Errorf("read startup state directory registry: %w", err)
	}
	report := StartupReport{Directories: len(directories)}
	for _, directory := range directories {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		config := vmdconfig.Default()
		timeout := s.PerDirectoryTimeout
		if registry, ok := s.Registry.(StateDirectoryConfigurationRegistry); ok {
			registered, configErr := registry.Configuration(directory)
			if configErr != nil {
				report.Warnings = append(report.Warnings, fmt.Errorf("read configuration for startup state directory %s: %w", directory, configErr))
				continue
			}
			config = registered
			timeout = config.StartupReconciliationTimeout
		}
		if timeout <= 0 {
			timeout = vmdconfig.Default().StartupReconciliationTimeout
		}
		runtime, openErr := s.Open(directory, config)
		if openErr != nil {
			report.Warnings = append(report.Warnings, fmt.Errorf("open state directory %s for startup reconciliation: %w", directory, openErr))
			continue
		}
		reconcileCtx, cancel := context.WithTimeout(ctx, timeout)
		reconcileErr := diagnostic.WithTimeoutSetting(ctx, reconcileCtx, runtime.Reconcile(reconcileCtx), "startup-reconciliation", timeout)
		cancel()
		closeErr := error(nil)
		if runtime.Close != nil {
			closeErr = runtime.Close()
		}
		if err := errors.Join(reconcileErr, closeErr); err != nil {
			report.Warnings = append(report.Warnings, fmt.Errorf("reconcile state directory %s at daemon startup: %w", directory, err))
			continue
		}
		report.Reconciled++
	}
	return report, nil
}
