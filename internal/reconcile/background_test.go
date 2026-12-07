// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestBackgroundServiceDoesNotStarvePendingDirectory(t *testing.T) {
	service := NewBackgroundService(nil)
	config := vmdconfig.Default()
	service.Request("/state/a", config)
	service.Request("/state/b", config)
	first, ok := service.take()
	if !ok || first.directory != "/state/a" {
		t.Fatalf("first sweep = %v, present = %t", first, ok)
	}
	service.Request("/state/a", config)
	second, ok := service.take()
	if !ok || second.directory != "/state/b" {
		t.Fatalf("next sweep = %v, present = %t; want already-pending b", second, ok)
	}
}

func TestBackgroundServiceCoalescesQueuedRequestsByStateDirectory(t *testing.T) {
	first := vmdconfig.Default()
	second := first
	second.ReconciliationTimeout = 47 * time.Millisecond
	var mu sync.Mutex
	var opened []string
	var received []vmdconfig.VMDConfig
	var closed int
	ctx, cancel := context.WithCancel(t.Context())
	service := NewBackgroundService(func(directory string, config vmdconfig.VMDConfig) (StartupRuntime, error) {
		mu.Lock()
		opened = append(opened, directory)
		received = append(received, config)
		mu.Unlock()
		return StartupRuntime{
			Reconcile: func(context.Context) error {
				mu.Lock()
				count := len(opened)
				mu.Unlock()
				if count == 2 {
					cancel()
				}
				return nil
			},
			Close: func() error {
				mu.Lock()
				closed++
				mu.Unlock()
				return nil
			},
		}, nil
	})
	service.Request("/state/b", first)
	service.Request("/state/a", first)
	service.Request("/state/a", second)

	if err := service.Run(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := map[string]vmdconfig.VMDConfig{"/state/b": first, "/state/a": second}
	if len(opened) != len(want) {
		t.Fatalf("opened directories = %v", opened)
	}
	for i, dir := range opened {
		if received[i] != want[dir] {
			t.Fatalf("unexpected configuration for %s", dir)
		}
		delete(want, dir)
	}
	if closed != 2 {
		t.Fatalf("closed runtimes = %d, want 2", closed)
	}
}

func TestBackgroundServiceCoalescesSignalsWhileDirectoryIsRunning(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	var mu sync.Mutex
	runs := 0
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{Reconcile: func(ctx context.Context) error {
			mu.Lock()
			runs++
			current := runs
			mu.Unlock()
			if current == 1 {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			} else {
				cancel()
			}
			return nil
		}}, nil
	})
	service.Request("/state/project", vmdconfig.Default())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first reconciliation did not start")
	}
	service.Request("/state/project", vmdconfig.Default())
	service.Request("/state/project", vmdconfig.Default())
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("background service did not stop")
	}
	mu.Lock()
	defer mu.Unlock()
	if runs != 2 {
		t.Fatalf("reconciliation runs = %d, want 2", runs)
	}
}

func TestBackgroundServiceCoalescesExactMachineRequests(t *testing.T) {
	first := vmdconfig.Default()
	second := first
	second.ReconciliationTimeout = 47 * time.Second
	var mu sync.Mutex
	var machines []string
	configs := make(map[string]vmdconfig.VMDConfig)
	ctx, cancel := context.WithCancel(t.Context())
	service := NewBackgroundService(func(_ string, config vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{ReconcileMachine: func(_ context.Context, machineID string) error {
			mu.Lock()
			machines = append(machines, machineID)
			configs[machineID] = config
			if len(machines) == 2 {
				cancel()
			}
			mu.Unlock()
			return nil
		}}, nil
	})
	service.RequestMachine("/state/project", first, "machine-b")
	service.RequestMachine("/state/project", first, "machine-a")
	service.RequestMachine("/state/project", second, "machine-a")
	if err := service.Run(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	sort.Strings(machines)
	if !reflect.DeepEqual(machines, []string{"machine-a", "machine-b"}) {
		t.Fatalf("reconciled machines = %#v", machines)
	}
	if len(configs) != 2 || configs["machine-a"] != second || configs["machine-b"] != first {
		t.Fatalf("reconciliation configurations = %#v", configs)
	}
}

func TestBackgroundExactRequestsDoNotBlockUnrelatedTargets(t *testing.T) {
	for _, directory := range []string{"/state/project", "/state/another-project"} {
		t.Run(directory, func(t *testing.T) {
			testBackgroundExactIsolation(t, directory)
		})
	}
}

func testBackgroundExactIsolation(t *testing.T, secondDirectory string) {
	t.Helper()
	started := make(chan string, 4)
	releaseFirst := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{ReconcileMachine: func(ctx context.Context, id string) error {
			started <- id
			if id == "machine-a" {
				select {
				case <-releaseFirst:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}}, nil
	})
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	awaitStarted := func(want string) {
		t.Helper()
		select {
		case id := <-started:
			if id != want {
				t.Fatalf("started %s, want %s", id, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s blocked behind an unrelated target", want)
		}
	}
	service.RequestMachine("/state/project", vmdconfig.Default(), "machine-a")
	awaitStarted("machine-a")
	service.RequestMachine("/state/project", vmdconfig.Default(), "machine-a")
	service.RequestMachine("/state/project", vmdconfig.Default(), "machine-a")
	service.RequestMachine(secondDirectory, vmdconfig.Default(), "machine-b")
	awaitStarted("machine-b")
	close(releaseFirst)
	awaitStarted("machine-a")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundExactRequestRunsDuringDirectoryMaintenance(t *testing.T) {
	fullStarted := make(chan context.Context, 1)
	release := make(chan struct{})
	exactStarted := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{
			Reconcile: func(ctx context.Context) error {
				fullStarted <- ctx
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			ReconcileMachine: func(context.Context, string) error {
				close(exactStarted)
				return nil
			},
		}, nil
	})
	service.Request("/state/a-project", vmdconfig.Default())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	var active context.Context
	select {
	case active = <-fullStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("full reconciliation did not start")
	}
	service.RequestMachine("/state/a-project", vmdconfig.Default(), "machine-a")
	select {
	case <-exactStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("exact recovery waited behind directory maintenance")
	}
	if active.Err() != nil {
		t.Fatal("exact request canceled active sweep")
	}
	close(release)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundServiceRejectsMissingRuntimeFactory(t *testing.T) {
	service := NewBackgroundService(nil)
	if err := service.Run(t.Context()); err == nil {
		t.Fatal("Run() error = nil")
	}
}

func TestBackgroundServiceDoesNotWarnWhenDaemonCancellationStopsReconciliation(t *testing.T) {
	started := make(chan struct{})
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{Reconcile: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "saved state cannot be read", Cause: ctx.Err()}
		}}, nil
	})
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelWarn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(logging.WithLogger(t.Context(), logger))
	service.Request("/state/project", vmdconfig.Default())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("background service did not stop")
	}
	if output.Len() != 0 {
		t.Fatalf("shutdown log = %q, want no warning", output.String())
	}
}

func TestBackgroundRequestRetriesObservationWithoutAnotherNotification(t *testing.T) {
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelWarn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(logging.WithLogger(t.Context(), logger), 5*time.Second)
	defer cancel()
	finished := make(chan struct{})
	attempts, closed := 0, 0
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{
			ReconcileMachine: func(context.Context, string) error {
				attempts++
				if attempts < 3 {
					return errors.New("QMP observation transport unavailable")
				}
				return nil
			},
			Close: func() error {
				closed++
				if closed == 3 {
					close(finished)
				}
				return nil
			},
		}, nil
	})
	service.RequestMachine("/state/project", vmdconfig.Default(), "target")
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	select {
	case <-finished:
	case <-ctx.Done():
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if attempts != 3 || closed != 3 {
		t.Fatalf("attempts=%d closed=%d", attempts, closed)
	}
	if bytes.Count(output.Bytes(), []byte("QMP observation transport unavailable")) != 2 || !bytes.Contains(output.Bytes(), []byte("retry_count=2")) {
		t.Fatalf("retry log lost cause or count: %s", output.String())
	}
}

func TestBackgroundDirectoryFailureYieldsWithoutRetry(t *testing.T) {
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelWarn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(logging.WithLogger(t.Context(), logger), time.Second)
	defer cancel()
	attempts, closed := 0, 0
	service := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		return StartupRuntime{
			Reconcile: func(context.Context) error {
				attempts++
				return errors.New("saved state schema is invalid")
			},
			Close: func() error { closed++; return nil },
		}, nil
	})
	service.Request("/state/old", vmdconfig.Default())
	request, ok := service.take()
	if !ok {
		t.Fatal("directory pass missing")
	}
	service.runRequest(ctx, request)
	if attempts != 1 || closed != 1 {
		t.Fatalf("attempts=%d closed=%d; directory failure must release its pass", attempts, closed)
	}
	if bytes.Count(output.Bytes(), []byte("saved state schema is invalid")) != 1 {
		t.Fatalf("directory failure must be logged once: %s", output.String())
	}
}
