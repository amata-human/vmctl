// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type teardownDiscoveryBackend struct {
	*fakeBackend
	discoveryObserver
	seen []string
}

func (b *teardownDiscoveryBackend) DiscoverRuntimes(ctx context.Context, m domain.Machine) ([]backend.RuntimeDiscovery, error) {
	b.seen = append(b.seen, m.ID)
	return b.discoveryObserver.DiscoverRuntimes(ctx, m)
}

func TestTeardownDiscoveryPreservesRuntimeSafetyWithoutBootReplay(t *testing.T) {
	live := backend.RuntimeDiscovery{Alive: true, Runtime: domain.Runtime{Generation: "generation", PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock", PID: 4242, ProcessStartTime: 73, HostBootID: "host"}}
	incomplete := live
	incomplete.Runtime.HostBootID = ""
	probeError := errors.New("discovery failed")
	for _, tc := range []struct {
		name       string
		discovered []backend.RuntimeDiscovery
		intent     bool
		cause      error
		wantError  string
	}{
		{name: "live", discovered: []backend.RuntimeDiscovery{live}},
		{name: "ambiguous", discovered: []backend.RuntimeDiscovery{live, live}, wantError: "machine has an orphaned runtime\n  machine: node\n  saved state: stopped\n  discovered runtimes: 2\n  hint: inspect the machine runtime directory before retrying"},
		{name: "incomplete", discovered: []backend.RuntimeDiscovery{incomplete}, wantError: "discovered machine runtime cannot be adopted safely\n  machine: node\n  runtime generation: generation\n  hint: inspect the discovered runtime identity and locator before retrying"},
		{name: "interrupted restore", intent: true},
		{name: "intent with untracked runtime", intent: true, discovered: []backend.RuntimeDiscovery{live}, wantError: "accepted boot has no saved runtime locator\n  machine: node"},
		{name: "probe failure", cause: probeError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			m := domain.Machine{ID: "machine", Name: "node", Stack: "target", State: domain.MachineStopped}
			if tc.intent {
				m.BootIntent = &domain.BootIntent{ID: "restore", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, RestoreExecution: "/saved/execution.bin", LeavePaused: true}
			}
			if err := store.Add(t.Context(), m); err != nil {
				t.Fatal(err)
			}
			stored, err := store.Resolve(t.Context(), m.ID)
			if err != nil {
				t.Fatal(err)
			}
			other := domain.Machine{ID: "unrelated", Name: "other", Stack: "other", State: domain.MachineStopped}
			if err := store.Add(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			runtime := &teardownDiscoveryBackend{fakeBackend: &fakeBackend{}, discoveryObserver: discoveryObserver{discovered: tc.discovered, err: tc.cause}}
			service := NewMachineService(store, nil, runtime, nil)
			_, err = withMachineOperationClaim(t.Context(), store, m.ID, func(string) (struct{}, error) {
				return struct{}{}, service.discoverForCleanup(t.Context(), m.ID, true)
			})
			if tc.cause != nil {
				if !errors.Is(err, tc.cause) {
					t.Fatalf("lost cause: %v", err)
				}
			} else if tc.wantError != "" {
				if err == nil || err.Error() != tc.wantError {
					t.Fatalf("error = %v, want %s", err, tc.wantError)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(runtime.seen, []string{"machine"}) || len(runtime.commands) != 0 {
				t.Fatalf("discovery scope or boot replay: seen=%v commands=%v", runtime.seen, runtime.commands)
			}
			current, err := store.Resolve(t.Context(), m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "live" {
				if current.Runtime == nil || current.Runtime.PID != live.Runtime.PID || current.State != domain.MachineStopped {
					t.Fatalf("live runtime not adopted: %+v", current)
				}
			} else if current.Runtime != nil || current.State != domain.MachineStopped || !reflect.DeepEqual(current.BootIntent, stored.BootIntent) {
				t.Fatalf("unsafe discovery changed machine: %+v", current)
			}
		})
	}
}
