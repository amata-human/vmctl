// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestReconcileFailedLaunchWithUnpublishedPasstPID(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux process inventory")
	}
	for _, phase := range []domain.RuntimePhase{domain.RuntimeLaunching, domain.RuntimeCleaning} {
		t.Run(string(phase), func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			directory := t.TempDir()
			for name, content := range map[string]string{"egress.json": `{"version":1,"forwards":[]}`, "passt.pid": ""} {
				if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			machine := domain.Machine{ID: "failed-launch", Name: "failed-launch", State: domain.MachineStopped, Runtime: &domain.Runtime{
				Generation: "generation", Phase: phase, PIDFile: filepath.Join(directory, "qemu.pid"), QMPPath: filepath.Join(directory, "qmp.sock"),
			}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			client := toolqemu.NewLive(directory)
			backend := qemubackend.NewWithClient(client)
			network := &recordingNetwork{}
			recovery := machineRecovery{Store: store, Identity: backend, Launch: backend, Network: network}
			if err := recovery.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			current, err := store.MachineByID(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Runtime != nil || current.State != domain.MachineStopped || len(network.released) != 1 {
				t.Fatalf("failed launch was not reconciled: machine=%+v released=%d", current, len(network.released))
			}
		})
	}
}
