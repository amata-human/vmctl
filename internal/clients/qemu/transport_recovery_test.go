// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/clients/passt"
	process "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"testing"
)

type recoveringEgress struct {
	Egress
	calls int
}

func (e *recoveringEgress) Ensure(context.Context, string, []passt.Forward) error {
	e.calls++
	return nil
}
func TestTransportRecoveryRequiresMatchingLiveQEMU(t *testing.T) {
	for _, state := range []string{"alive", "dead", "reused"} {
		t.Run(state, func(t *testing.T) {
			transport := &recoveringEgress{}
			identity := process.Identity{PID: 42, StartTime: 73, HostBootID: "boot"}
			if state == "reused" {
				identity.StartTime++
			}
			client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Egress: transport, InspectProcess: func(string) (process.Identity, bool, error) { return identity, state != "dead", nil }}
			err := client.ReconcileTransport(t.Context(), Target{Runtime: Runtime{PID: 42, ProcessStartTime: 73, HostBootID: "boot", PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}, nil)
			if state == "reused" {
				if err == nil {
					t.Fatal("reused PID accepted")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			expected := 0
			if state == "alive" {
				expected = 1
			}
			if transport.calls != expected {
				t.Fatalf("recovery calls=%d, want %d", transport.calls, expected)
			}
		})
	}
}
