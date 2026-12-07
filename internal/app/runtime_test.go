// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestStartupStateValidationDoesNotRecreateMissingDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "removed-state")
	err := validateStartupState(directory)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validateStartupState() error = %v, want missing state", err)
	}
	if _, statErr := os.Lstat(directory); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("removed state directory was recreated: %v", statErr)
	}
}

func TestRuntimeFactoryScopesMachineServiceToStore(t *testing.T) {
	directory := t.TempDir()
	factory := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})
	runtime, err := factory(t.Context(), Scope{StateDir: directory, WorkingDir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	response, err := runtime.Machines.Create(t.Context(), CreateMachineRequest{Name: "node"})
	if err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(directory)
	defer func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	stored, err := store.Resolve(t.Context(), response.Machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != "node" || stored.ID != response.Machine.ID {
		t.Fatalf("stored machine = %#v, response = %#v", stored, response.Machine)
	}
	key, err := store.DefaultKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if stored.Env[guestenv.SSHAuthorizedKeyEnvironment] != strings.TrimSpace(string(publicKey)) {
		t.Fatalf("stored environment = %#v, public key = %q", stored.Env, publicKey)
	}
}

func TestRuntimeFactoryRequiresStateDirectory(t *testing.T) {
	factory := NewRuntimeFactory(RuntimeDependencies{})
	_, err := factory(t.Context(), Scope{})
	if err == nil {
		t.Fatal("factory() error = nil")
	}
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("factory() error = %v", err)
	}
}

func TestRuntimeFactoryIsolatesScopes(t *testing.T) {
	factory := NewRuntimeFactory(RuntimeDependencies{})
	firstDirectory := t.TempDir()
	first, err := factory(t.Context(), Scope{StateDir: firstDirectory})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	secondDirectory := t.TempDir()
	second, err := factory(t.Context(), Scope{StateDir: secondDirectory})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	created, err := first.Machines.Create(t.Context(), CreateMachineRequest{Name: "first"})
	if err != nil {
		t.Fatal(err)
	}
	secondStore := state.MustNew(secondDirectory)
	defer func() {
		if err := secondStore.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := secondStore.Resolve(t.Context(), created.Machine.ID); err == nil {
		t.Fatal("second scope resolved first scope's machine")
	} else if !diagnostic.IsCode(err, diagnostic.CodeNotFound) {
		t.Fatalf("second scope lookup error = %v", err)
	}
}

func TestDaemonCommandRefreshesWatchesWithoutInterruptingMaintenance(t *testing.T) {
	cause := errors.New("command failed")
	commandFinished := false
	configured := false
	requested := make(chan vmd.CommandInvocation, 1)
	runner := daemonCommandWithRuntimeWatches(func(_ context.Context, invocation vmd.CommandInvocation) (int, error) {
		if !configured {
			t.Fatal("command started before runtime configuration was installed")
		}
		commandFinished = true
		return 23, cause
	}, func(directory string, config vmdconfig.VMDConfig) {
		if commandFinished {
			t.Fatal("runtime configuration installed after command completion")
		}
		if directory != "/state/project" || config != vmdconfig.Default() {
			t.Fatalf("runtime configuration = %q, %+v", directory, config)
		}
		configured = true
	}, func(directory string, config vmdconfig.VMDConfig) {
		if !commandFinished {
			t.Fatal("runtime watches refreshed before command completion")
		}
		requested <- vmd.CommandInvocation{StateDir: directory, Configuration: config}
	})
	config := vmdconfig.Default()
	exitCode, err := runner(t.Context(), vmd.CommandInvocation{StateDir: "/state/project", Configuration: config})
	if exitCode != 23 || !errors.Is(err, cause) {
		t.Fatalf("runner() = exit %d, %v", exitCode, err)
	}
	select {
	case invocation := <-requested:
		if invocation.StateDir != "/state/project" || invocation.Configuration != config {
			t.Fatalf("monitor refresh = %#v", invocation)
		}
	default:
		t.Fatal("completed command did not refresh runtime watches")
	}
}

func TestDaemonBackgroundServiceFailureCancelsPeers(t *testing.T) {
	cause := errors.New("monitor failed")
	peerCanceled := make(chan struct{})
	err := runDaemonBackgroundServices(t.Context(),
		func(context.Context) error { return cause },
		func(ctx context.Context) error {
			<-ctx.Done()
			close(peerCanceled)
			return nil
		},
	)
	if !errors.Is(err, cause) {
		t.Fatalf("runDaemonBackgroundServices() error = %v, want %v", err, cause)
	}
	select {
	case <-peerCanceled:
	default:
		t.Fatal("background service failure did not stop its peer")
	}
}

func TestDaemonBackgroundServicesValidateBeforeStarting(t *testing.T) {
	started := false
	err := runDaemonBackgroundServices(t.Context(), func(context.Context) error {
		started = true
		return nil
	}, nil)
	if err == nil {
		t.Fatal("runDaemonBackgroundServices() error = nil")
	}
	if started {
		t.Fatal("background service started before all dependencies were validated")
	}
}

func TestRuntimeReconciliationAttemptsEveryPhase(t *testing.T) {
	first := errors.New("media cleanup unavailable")
	second := errors.New("stack cleanup unavailable")
	calls := 0
	err := reconcileRuntimePhases(t.Context(),
		func(context.Context) error { calls++; return first },
		func(context.Context) error { calls++; return second },
		func(context.Context) error { calls++; return nil },
	)
	if calls != 3 || !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("phase attempts = %d, failures = %v", calls, err)
	}
}

func TestRuntimeReconciliationHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	err := reconcileRuntimePhases(ctx,
		func(context.Context) error { cancel(); return context.Canceled },
		func(context.Context) error { t.Fatal("phase started after cancellation"); return nil },
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestBackgroundRetainsAnchorsAfterMachineRecoveryFailure(t *testing.T) {
	failure := errors.New("runtime discovery unavailable")
	cleaned := false
	err := reconcileMachineDependencies(t.Context(), func(context.Context) error { return failure }, func(context.Context) error { cleaned = true; return nil })
	if !errors.Is(err, failure) || cleaned {
		t.Fatalf("cleanup=%t error=%v", cleaned, err)
	}
}

func TestFailingMachineYieldsSweepAndRetriesAfterMaintenance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var failedAttempts, healthyPasses atomic.Int32
		var repaired atomic.Bool
		recovered := make(chan struct{}, 1)
		failure := errors.New("runtime unavailable")
		service := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
			return reconcile.StartupRuntime{ReconcileMachine: func(_ context.Context, id string) error {
				switch id {
				case "broken":
					if !repaired.Load() {
						failedAttempts.Add(1)
						return failure
					}
					select {
					case recovered <- struct{}{}:
					default:
					}
				case "healthy":
					healthyPasses.Add(1)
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

		sweepCtx, endSweep := context.WithTimeout(ctx, time.Second)
		defer endSweep()
		maintained := false
		err := reconcileMachineDependencies(sweepCtx, func(ctx context.Context) error {
			return service.CheckMachines(ctx, "dir", vmdconfig.Default(), []string{"broken", "healthy"})
		}, func(context.Context) error {
			maintained = true
			return nil
		})
		if err != nil || !maintained || failedAttempts.Load() == 0 || healthyPasses.Load() != 1 {
			t.Fatalf("directory maintenance ran=%t, broken machine failures=%d, healthy passes=%d, sweep error=%v", maintained, failedAttempts.Load(), healthyPasses.Load(), err)
		}

		// Repair the dependency without submitting another job. The failed work must still be eligible.
		repaired.Store(true)
		select {
		case <-recovered:
		case <-time.After(time.Minute):
			t.Fatal("failed machine was never retried after maintenance")
		}
	})
}
