// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestInspectResolvesNamesAndPrefixes(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{ID: "12345678-abcd", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{machine.Name, "12345678", machine.ID} {
		t.Run(target, func(t *testing.T) {

			application := machineApplication{config: MachineServiceConfig{
				VMDConfig: vmdconfig.Default(), ResolveMachine: store.Resolve,
			}}
			if _, err := application.inspect(t.Context(), MachineTargetRequest{Target: target}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
