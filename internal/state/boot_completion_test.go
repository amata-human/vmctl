// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestBootCompletionCommitsRequestAndSelectionAtomically(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			store := MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			for _, m := range []domain.Machine{{ID: "bmc", Name: "bmc", State: domain.MachineRunning}, {ID: "target", Name: "target", State: domain.MachineStopped}} {
				if err := store.Add(t.Context(), m); err != nil {
					t.Fatal(err)
				}
			}
			operation := domain.PowerOperation{ID: "power", SourceBMCMachineID: "bmc", TargetMachineID: "target", Action: domain.PowerActionOn, Status: domain.PowerOperationAccepted, Phase: "accepted", CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0)}
			if err := store.AddPowerOperation(t.Context(), operation); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
				m.BootSetting = testNetworkSetting(true)
				intent := bootselection.Reserve(*m, "intent")
				m.BootIntent = &intent
				m.BootIntent.PowerOperationID = operation.ID
				m.Runtime = &domain.Runtime{Generation: "same-generation", Phase: domain.RuntimeLaunching}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			injected := errors.New("completion interrupted")
			_, err := store.CompleteBoot(t.Context(), "target", "intent", func(m *domain.Machine) error {
				m.State = domain.MachineRunning
				m.Runtime.Phase = domain.RuntimeRunning
				m.Runtime.StartedAt = time.Unix(2, 0)
				if err := bootselection.Complete(m, "intent"); err != nil {
					return err
				}
				if fail {
					return injected
				}
				return nil
			})
			if fail && !errors.Is(err, injected) || !fail && err != nil {
				t.Fatal(err)
			}
			m, err := store.Resolve(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			op, err := store.PowerOperation(t.Context(), "power")
			if err != nil {
				t.Fatal(err)
			}
			if fail {
				if m.State != domain.MachineStopped || m.BootIntent == nil || m.BootSetting == nil || op.Status != domain.PowerOperationAccepted {
					t.Fatalf("partial commit: machine=%+v operation=%+v", m, op)
				}
			} else {
				if m.State != domain.MachineRunning || m.BootIntent != nil || m.BootSetting != nil || op.Status != domain.PowerOperationSucceeded {
					t.Fatalf("incomplete commit: machine=%+v operation=%+v", m, op)
				}
			}
		})
	}
}

func TestBootCompletionAllowsPausedCheckpointOnlyWithRestoreIntent(t *testing.T) {
	for _, restore := range []bool{false, true} {
		t.Run(fmt.Sprint(restore), func(t *testing.T) {
			store := MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			intent := &domain.BootIntent{ID: "intent", LeavePaused: true, Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}
			if restore {
				intent.RestoreExecution = "/execution.bin"
			}
			if err := store.Add(t.Context(), domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped, BootIntent: intent}); err != nil {
				t.Fatal(err)
			}
			_, err := store.CompleteBoot(t.Context(), "target", "intent", func(m *domain.Machine) error {
				m.State = domain.MachineFrozen
				m.Runtime = &domain.Runtime{Generation: "restored", Phase: domain.RuntimeRunning}
				m.BootIntent = nil
				return nil
			})
			if (err == nil) != restore {
				t.Fatalf("restore=%v error=%v", restore, err)
			}
		})
	}
}
