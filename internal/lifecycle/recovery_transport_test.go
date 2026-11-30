// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type transportObserver struct {
	identityObserver
	calls        int
	transportErr error
}

func (o *transportObserver) ReconcileTransport(context.Context, domain.Machine) error {
	o.calls++
	return o.transportErr
}

func TestRecoveryRepairsTransportOnlyForVerifiedRunningVM(t *testing.T) {
	for _, alive := range []bool{true, false} {
		name := "stopped"
		if alive {
			name = "running"
		}
		t.Run(name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			machine := domain.Machine{ID: "transport-machine", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "generation", Phase: domain.RuntimeRunning, PIDFile: "/runtime/qemu.pid", PID: 42, ProcessStartTime: 73, HostBootID: "boot"}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			cause := errors.New("transport restart failed")
			observer := &transportObserver{identityObserver: identityObserver{alive: alive, identity: domain.ProcessIdentity{PID: 42, StartTime: 73, HostBootID: "boot"}}, transportErr: cause}
			recovery := newMachineRecovery(store, nil, observer)
			err := recovery.ReconcileMachine(t.Context(), machine.ID)
			if alive {
				if !errors.Is(err, cause) || observer.calls != 1 {
					t.Fatalf("calls=%d err=%v", observer.calls, err)
				}
			} else {
				if err != nil || observer.calls != 0 {
					t.Fatalf("calls=%d err=%v", observer.calls, err)
				}
			}
		})
	}
}
