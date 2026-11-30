// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestBackgroundQuietDirectoryDoesNotBlockOtherDirectories(t *testing.T) {
	priority := NewBackgroundPriority(time.Hour)
	priority.NotifyForeground("/state/a")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var ran bool
	service := NewBackgroundService(func(directory string, _ vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{ReconcileMachine: func(context.Context, string) error {
			if directory == "/state/b" {
				ran = true
				cancel()
			}
			return nil
		}}, nil
	}, priority)
	service.RequestMachine("/state/a", vmdconfig.Default(), "machine-a")
	service.RequestMachine("/state/b", vmdconfig.Default(), "machine-b")
	if err := service.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("quiet period blocked an unrelated state directory")
	}
}

func TestBackgroundPreemptedExactRequestPreservesNewestPendingConfig(t *testing.T) {
	priority := NewBackgroundPriority(time.Millisecond)
	started := make(chan vmdconfig.VMDConfig, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := NewBackgroundService(func(_ string, config vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{ReconcileMachine: func(ctx context.Context, _ string) error {
			started <- config
			<-ctx.Done()
			return ctx.Err()
		}}, nil
	}, priority)
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	awaitConfig := func(want vmdconfig.VMDConfig) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("config = %#v, want %#v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("exact reconciliation did not resume")
		}
	}
	first := vmdconfig.Default()
	service.RequestMachine("/state/project", first, "machine-a")
	awaitConfig(first)
	second := first
	second.ReconciliationTimeout = time.Minute
	service.RequestMachine("/state/project", second, "machine-a")
	third := second
	third.ReconciliationTimeout = 2 * time.Minute
	service.RequestMachine("/state/project", third, "machine-a")
	priority.NotifyForeground("/state/project")
	awaitConfig(third)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundShutdownJoinsExactRuntimeCleanup(t *testing.T) {
	started := make(chan struct{})
	closing := make(chan struct{})
	releaseClose := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer close(releaseClose)
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{
			ReconcileMachine: func(ctx context.Context, _ string) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			},
			Close: func() error {
				close(closing)
				<-releaseClose
				return nil
			},
		}, nil
	})
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	service.RequestMachine("/state/project", vmdconfig.Default(), "machine-a")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("exact reconciliation did not start")
	}
	cancel()
	select {
	case <-closing:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not cancel exact reconciliation")
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned before runtime cleanup finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	releaseClose <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not join exact reconciliation")
	}
}
