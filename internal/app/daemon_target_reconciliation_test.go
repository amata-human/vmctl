// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestDaemonRecoverySelectsStackPortAndDeduplicatesMachines(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, machine := range []domain.Machine{
		{ID: "aa1", Name: "first", Stack: "selected", State: domain.MachineStopped, Publications: []domain.PortPublication{{ListenAddress: "127.0.0.1", HostPort: 2222, GuestPort: 22, Protocol: "tcp"}}},
		{ID: "aa2", Name: "second", Stack: "selected", State: domain.MachineStopped},
		{ID: "bb1", Name: "unrelated", Stack: "other", State: domain.MachineStopped, Publications: []domain.PortPublication{
			{ListenAddress: "127.0.0.2", HostPort: 2222, GuestPort: 22, Protocol: "tcp"},
			{ListenAddress: "127.0.0.1", HostPort: 2222, GuestPort: 22, Protocol: "udp"},
		}},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	for name, test := range map[string]struct {
		targets recoveryTargets
		want    []string
	}{
		"stack":             {recoveryTargets{stack: "selected"}, []string{"aa1", "aa2"}},
		"port":              {recoveryTargets{endpoint: domain.PublicationEndpoint{Address: "127.0.0.1", Port: 2222, Protocol: "tcp"}}, []string{"aa1"}},
		"duplicate aliases": {recoveryTargets{machines: []string{"first", "aa1"}}, []string{"aa1"}},
		"exact ID":          {recoveryTargets{machines: []string{"aa2"}, exact: true}, []string{"aa2"}},
		"repair":            {recoveryTargets{machines: []string{"missing"}, skipTargetRecovery: true}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			r := requestRecovery{store: store, daemonManaged: true, timeout: time.Second, stacks: vmstack.NewStackService(store, nil), recoverMachine: func(_ context.Context, id string) error { got = append(got, id); return nil }}
			if err := r.before(t.Context(), test.targets); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("recovered %v, want %v", got, test.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := requestRecovery{daemonManaged: true}
	if err := r.before(ctx, recoveryTargets{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled recovery: %v", err)
	}
}

func TestDaemonNetworkRecoveryValidatesOnlySelectedAnchor(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, network := range []domain.Network{{ID: "selected-id", Name: "selected"}, {ID: "unrelated-id", Name: "unrelated"}} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	var checked []string
	r := requestRecovery{store: store, daemonManaged: true, timeout: time.Second,
		validateAnchor: func(_ context.Context, id string) error { checked = append(checked, id); return nil },
		anchor:         func(context.Context, string) error { t.Error("targeted pass attempted anchor reclamation"); return nil },
	}
	if err := r.before(t.Context(), recoveryTargets{networks: []string{"selected", "selected-id"}}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(checked, []string{"selected-id"}) {
		t.Fatalf("validated %v", checked)
	}
}

func TestDaemonLifecycleRequestRecoversOnlyTarget(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	for _, machine := range []domain.Machine{
		{ID: "target-id", Name: "target", State: domain.MachineStopped},
		{ID: "unrelated-id", Name: "unrelated", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/unavailable/qemu.pid"}},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var recovered []string
	factory := NewRuntimeFactory(RuntimeDependencies{MachineRecovery: func(*state.Store) func(context.Context, string) error {
		return func(_ context.Context, id string) error { recovered = append(recovered, id); return nil }
	}})
	runtime, err := factory(t.Context(), Scope{StateDir: directory, DaemonRequest: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := runtime.Machines.Stop(t.Context(), MachineTargetRequest{Target: "target"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recovered, []string{"target-id"}) {
		t.Fatalf("CLI recovered %v, want only target-id", recovered)
	}
	recovered = nil
	executor := powerExecutor{factory: factory, stderr: io.Discard}
	if err := executor.Apply(t.Context(), directory, "target", "GracefulShutdown", vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recovered, []string{"target-id"}) {
		t.Fatalf("BMC recovered %v, want only target-id", recovered)
	}
	recovered = nil
	if _, err := executor.Inspect(t.Context(), directory, "target-id", vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Machines.List(t.Context(), ListMachinesRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Machines.Inspect(t.Context(), MachineTargetRequest{Target: "target"}); err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 0 {
		t.Fatalf("diagnostic reads recovered machines: %v", recovered)
	}
}

func TestDaemonTargetRecoveryFailureStopsOperation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{ID: "target-id", Name: "target", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("target recovery failed")
	for _, timeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "failure", true: "timeout"}[timeout], func(t *testing.T) {
			called := false
			r := requestRecovery{store: store, daemonManaged: true, timeout: time.Millisecond, recoverMachine: func(ctx context.Context, id string) error {
				if id != "target-id" {
					t.Fatalf("recovered %q", id)
				}
				if timeout {
					<-ctx.Done()
					return ctx.Err()
				}
				return cause
			}}
			operation := withRequestRecovery(r, func(context.Context, StartMachineRequest) (MachineResponse, error) {
				called = true
				return MachineResponse{}, nil
			})
			_, err := operation(t.Context(), StartMachineRequest{Target: "target"})
			want := cause
			if timeout {
				want = context.DeadlineExceeded
			}
			if called || !errors.Is(err, want) {
				t.Fatalf("operation called=%t, error=%v, want %v", called, err, want)
			}
		})
	}
}
