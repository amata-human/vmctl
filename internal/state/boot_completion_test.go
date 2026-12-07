// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestBootCompletionCommitsRequestAndSelectionAtomically(t *testing.T) {
	for _, tc := range []struct {
		action domain.PowerAction
		fail   bool
	}{
		{domain.PowerActionOn, false},
		{domain.PowerActionGracefulRestart, false},
		{domain.PowerActionForceRestart, false},
		{domain.PowerActionForceRestart, true},
	} {
		fail := tc.fail
		name := "success"
		if fail {
			name = "rollback"
		}
		t.Run(string(tc.action)+"/"+name, func(t *testing.T) {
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
			operation := domain.PowerOperation{ID: "power", SourceBMCMachineID: "bmc", TargetMachineID: "target", Action: tc.action, Status: domain.PowerOperationAccepted, Phase: "accepted", CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0)}
			if err := store.AddPowerOperation(t.Context(), operation); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
				m.BootSetting = testNetworkSetting(true)
				intent := bootselection.Reserve(*m, "intent")
				intent.Force = tc.action == domain.PowerActionForceRestart
				m.BootIntent = &intent
				m.BootIntent.PowerOperationID = operation.ID
				m.Runtime = &domain.Runtime{Generation: "same-generation", Phase: domain.RuntimeLaunching}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			revision, err := store.MachineDesiredRevision(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
				m.DesiredState = domain.MachineFrozen
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if fail {
				// Interrupt the final write after the runtime, revision and timestamp
				// have all been updated inside the transaction.
				if _, err := store.db.ExecContext(t.Context(), `CREATE TRIGGER interrupt_ack BEFORE UPDATE OF status ON power_operations
					WHEN NEW.status='succeeded' BEGIN SELECT RAISE(ABORT,'completion interrupted'); END`); err != nil {
					t.Fatal(err)
				}
			}
			running, err := store.registerWait(t.Context(), "target", "running", "")
			if err != nil {
				t.Fatal(err)
			}
			operationWait, err := store.registerWait(t.Context(), "target", "", operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.CompleteBoot(t.Context(), "target", "intent", func(m *domain.Machine) error {
				m.State = domain.MachineRunning
				m.Runtime.Phase = domain.RuntimeRunning
				m.Runtime.StartedAt = time.Unix(2, 0)
				return bootselection.Complete(m, "intent")
			})
			if fail && (err == nil || !strings.Contains(err.Error(), "completion interrupted")) || !fail && err != nil {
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
			ack, err := readStore(t.Context(), store, func(r sqlRunner) (int64, error) {
				var ack int64
				err := r.QueryRowContext(t.Context(), "SELECT reconciled_revision FROM machines WHERE id='target'").Scan(&ack)
				return ack, err
			})
			if err != nil {
				t.Fatal(err)
			}
			if fail {
				if ack != 0 || m.LastReconciledAt != nil {
					t.Fatalf("rolled back completion acknowledged revision %d at %v", ack, m.LastReconciledAt)
				}
				if m.State != domain.MachineStopped || m.BootIntent == nil || m.BootSetting == nil || op.Status != domain.PowerOperationAccepted {
					t.Fatalf("partial commit: machine=%+v operation=%+v", m, op)
				}
			} else {
				select {
				case <-running.done:
					t.Fatal("older boot woke a waiter with a newer revision pending")
				default:
				}
				select {
				case <-operationWait.done:
					if operationWait.err != nil {
						t.Fatal(operationWait.err)
					}
				default:
					t.Fatal("completed operation failed to wake its waiter")
				}
				if ack != revision || m.LastReconciledAt == nil || m.DesiredState != domain.MachineFrozen {
					t.Fatalf("completion ack=%d, want %d, machine=%+v", ack, revision, m)
				}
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

func TestMachineWatchStateSurvivesReadsAndRuntimeLoss(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	if err := store.Add(ctx, domain.Machine{ID: "watch-target", Name: "watch-target", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, "watch-target", func(m *domain.Machine) error { m.State = domain.MachineStopped; return nil }); err != nil {
		t.Fatal(err)
	}
	m, err := store.Resolve(ctx, "watch-target")
	if err != nil {
		t.Fatal(err)
	}
	if m.DesiredState != domain.MachineRunning || m.State != domain.MachineStopped || m.LastReconciledAt != nil {
		t.Fatalf("unexpected snapshot: %+v", m)
	}
	revision, err := store.MachineDesiredRevision(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordMachineReconciled(ctx, m.ID, revision); err != nil {
		t.Fatal(err)
	}
	m, err = store.Resolve(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || m.LastReconciledAt == nil || rows[0].LastReconciledAt == nil || !rows[0].LastReconciledAt.Equal(*m.LastReconciledAt) {
		t.Fatal("list did not preserve the recorded completion time")
	}
}

func TestMigrationPreservesUnacknowledgedRevisionDuringBoot(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 71)
	insertPreBoardMachine(t, db, domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped})
	execMediaSQL(t, db, `INSERT INTO machine_boot_intents (machine_id,intent_id,selection_id,lifetime,option_json,force,accelerator)
		VALUES ('target','accepted','','once','{"source":"disk"}',1,'auto')`)
	execMediaSQL(t, db, "UPDATE machines SET desired_state='frozen' WHERE id='target'")
	closeTestResource(t, db)

	store := MustNew(dir)
	defer closeTestResource(t, store)
	saved, err := store.CompleteBoot(ctx, "target", "accepted", func(m *domain.Machine) error {
		m.Runtime = &domain.Runtime{Generation: "replacement", Phase: domain.RuntimeRunning}
		m.State = domain.MachineRunning
		m.BootIntent = nil
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var ack int64
	if err := store.db.QueryRowContext(ctx, "SELECT reconciled_revision FROM machines WHERE id='target'").Scan(&ack); err != nil {
		t.Fatal(err)
	}
	if ack != 0 || saved.DesiredState != domain.MachineFrozen || saved.LastObservedState != domain.MachineRunning || saved.LastReconciledAt == nil {
		t.Fatalf("migrated completion: ack=%d desired=%s observed=%s timestamp=%v", ack, saved.DesiredState, saved.LastObservedState, saved.LastReconciledAt)
	}
}
