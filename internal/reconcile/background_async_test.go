// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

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

func TestPeriodicSweepJoinsActiveKeyAndRunsOtherKeys(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan string, 4)
	release := make(chan struct{})
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{ReconcileMachine: func(ctx context.Context, id string) error {
			started <- id
			if id == "busy" {
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}}, nil
	})
	config := vmdconfig.Default()
	service.RequestMachine("dir", config, "busy")
	stopped := make(chan error, 1)
	go func() { stopped <- service.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()
	next := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("started %s; want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	next("busy")
	sweep := make(chan error, 1)
	go func() { sweep <- service.CheckMachines(ctx, "dir", config, []string{"busy", "free"}) }()
	next("free")
	select {
	case <-sweep:
		t.Fatal("sweep completed before busy key")
	default:
	}
	close(release)
	if err := <-sweep; err != nil {
		t.Fatal(err)
	}
	if len(started) != 0 {
		t.Fatal("periodic check duplicated active work")
	}
}

func TestRetryUsesQueuedPowerBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	short := vmdconfig.Default()
	short.ReconciliationTimeout = 40 * time.Millisecond
	long := short
	long.ReconciliationTimeout = time.Second
	started := make(chan time.Duration, 4)
	queued := make(chan struct{})
	service := NewBackgroundService(func(_ string, config vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{ReconcileMachine: func(attempt context.Context, _ string) error {
			started <- config.ReconciliationTimeout
			if config.ReconciliationTimeout == short.ReconciliationTimeout {
				select {
				case <-queued:
				case <-ctx.Done():
					return ctx.Err()
				}
				<-attempt.Done()
				return attempt.Err()
			}
			return nil
		}}, nil
	})
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	await := func(want time.Duration) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("attempt budget = %v, want %v", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	service.RequestMachine("dir", short, "node")
	await(short.ReconciliationTimeout)
	service.RequestMachine("dir", long, "node")
	service.RequestMachine("dir", short, "node")
	close(queued)
	await(long.ReconciliationTimeout)
}

func TestFreshRequestConsumesDelayedRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		attempts := 0
		service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
			return StartupRuntime{ReconcileMachine: func(context.Context, string) error {
				attempts++
				if attempts == 1 {
					return errors.New("runtime unavailable")
				}
				return nil
			}}, nil
		})
		stopped := make(chan error, 1)
		go func() { stopped <- service.Run(ctx) }()
		defer func() {
			cancel()
			if err := <-stopped; err != nil {
				t.Error(err)
			}
		}()
		service.RequestMachine("dir", vmdconfig.Default(), "node")
		synctest.Wait()
		if retries := service.MachineRetryCounts("dir"); retries["node"] != 1 || len(service.MachineRetryCounts("other")) != 0 {
			t.Fatalf("retry counts during backoff: %v", retries)
		}
		if attempts != 1 {
			t.Fatal("unexpected attempt count before backoff elapsed")
		}
		service.RequestMachine("dir", vmdconfig.Default(), "node")
		synctest.Wait()
		if attempts != 2 {
			t.Fatalf("fresh request waited behind retry timer: attempts=%d", attempts)
		}
		if retries := service.MachineRetryCounts("dir"); len(retries) != 0 {
			t.Fatalf("successful retry retained failures: %v", retries)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if attempts != 2 {
			t.Fatalf("stale timer duplicated completed work: attempts=%d", attempts)
		}
	})
}
