// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestWaitRetainsFirstMatchingCommit(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	for _, id := range []string{"vm", "other"} {
		if err := s.Add(ctx, domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	stamp := func(id string) time.Time {
		rev, err := s.MachineDesiredRevision(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RecordMachineReconciled(ctx, id, rev); err != nil {
			t.Fatal(err)
		}
		m, err := s.Resolve(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return *m.LastReconciledAt
	}
	w, err := s.registerWait(ctx, "vm", "stopped", "")
	if err != nil {
		t.Fatal(err)
	}
	stamp("other")
	if err := s.RecordMachineReconciled(ctx, "vm", -1); err == nil {
		t.Fatal("superseded observation committed")
	}
	select {
	case <-w.done:
		t.Fatal("matched before a new successful observation")
	default:
	}
	first := stamp("vm")
	if _, err := s.Update(ctx, "vm", func(m *domain.Machine) error { m.State = domain.MachineRunning; return nil }); err != nil {
		t.Fatal(err)
	}
	runningAt := stamp("vm")
	select {
	case <-w.done:
	default:
		t.Fatal("missed stopped observation")
	}
	if w.err != nil || w.result.Machine.LastObservedState != domain.MachineStopped || !first.Equal(*w.result.Machine.LastReconciledAt) {
		t.Fatalf("result %+v, err %v", w.result, w.err)
	}
	// No further reconciliation runs. The public wait must return this commit.
	waitCtx, stopWait := context.WithTimeout(ctx, time.Second)
	defer stopWait()
	result, err := s.WaitMachine(waitCtx, "vm", "running", "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Machine.LastObservedState != domain.MachineRunning || !runningAt.Equal(*result.Machine.LastReconciledAt) {
		t.Fatalf("wrong existing observation: %+v", result.Machine)
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := s.WaitMachine(ctx, "vm", "frozen", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if len(s.waiters) != 0 {
		t.Fatal("leaked watcher")
	}
}

func TestWaitPowerOperationMatchesOwnerAndTerminalResult(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	for _, id := range []string{"bmc", "target"} {
		if err := s.Add(ctx, domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	op := domain.PowerOperation{ID: "request", SourceBMCMachineID: "bmc", TargetMachineID: "target", Action: domain.PowerActionOn, Status: domain.PowerOperationAccepted, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := s.AddPowerOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WaitMachine(ctx, "bmc", "", op.ID); err == nil {
		t.Fatal("accepted wrong target")
	}
	w, err := s.registerWait(ctx, "target", "", op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FailPowerOperation(ctx, op.ID, "test", "test failure", "", formatTime(time.Now())); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
	default:
		t.Fatal("missed failure")
	}
	if w.err != nil || w.result.Operation.Status != domain.PowerOperationFailed {
		t.Fatalf("result %+v, err %v", w.result, w.err)
	}
	result, err := s.WaitMachine(ctx, "target", "", op.ID)
	if err != nil || result.Operation.Status != domain.PowerOperationFailed {
		t.Fatalf("terminal result %+v, err %v", result, err)
	}
}

func TestWaitReadyRequiresHealthyObservationFromCurrentBoot(t *testing.T) {
	w := machineWait{observed: "ready"}
	m := domain.Machine{LastObservedState: domain.MachineRunning, Runtime: &domain.Runtime{BootID: "current"}, ReadinessObservation: &domain.ProbeObservation{BootID: "previous", Status: domain.ProbeHealthy}}
	if w.matches(&m) {
		t.Fatal("matched previous boot")
	}
	m.ReadinessObservation.BootID = "current"
	m.ReadinessObservation.Status = domain.ProbeUnavailable
	if w.matches(&m) {
		t.Fatal("matched unavailable probe")
	}
	m.ReadinessObservation.Status = domain.ProbeHealthy
	if !w.matches(&m) {
		t.Fatal("missed healthy probe")
	}
}

func TestWaitIgnoresMatchingSnapshotWithPendingWork(t *testing.T) {
	for _, pending := range []string{"none", "restart", "force-stop", "revision"} {
		t.Run(pending, func(t *testing.T) {
			ctx := t.Context()
			s := MustNew(t.TempDir())
			defer closeTestResource(t, s)
			m := domain.Machine{ID: "node", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "gen", BootID: "boot", Phase: domain.RuntimeRunning}, ReadinessObservation: &domain.ProbeObservation{Kind: "readiness", BootID: "boot", Status: domain.ProbeHealthy, ObservedAt: time.Now().UTC()}}
			if err := s.Add(ctx, m); err != nil {
				t.Fatal(err)
			}
			revision, err := s.MachineDesiredRevision(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.RecordMachineReconciled(ctx, m.ID, revision); err != nil {
				t.Fatal(err)
			}
			switch pending {
			case "restart":
				_, err = s.Update(ctx, m.ID, func(m *domain.Machine) error {
					m.BootIntent = &domain.BootIntent{ID: "restart", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, Force: true}
					return nil
				})
			case "force-stop":
				_, err = s.RequestForceStop(ctx, m.ID, "off")
			case "revision":
				_, err = s.Update(ctx, m.ID, func(m *domain.Machine) error { m.DesiredState = domain.MachineFrozen; return nil })
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, observed := range []string{"running", "ready"} {
				w, err := s.registerWait(ctx, m.ID, observed, "")
				if err != nil {
					t.Fatal(err)
				}
				defer s.removeWait(w)
				select {
				case <-w.done:
					if pending != "none" || w.result.Machine == nil {
						t.Errorf("%s returned a snapshot with %s pending", observed, pending)
					}
				default:
					if pending == "none" {
						t.Errorf("%s did not return settled snapshot", observed)
					}
				}
			}
		})
	}
}

func TestReadyWaitWakesOnCommittedProbeWithoutSweep(t *testing.T) {
	s := MustNew(t.TempDir())
	defer closeTestResource(t, s)
	ctx := t.Context()
	const id = "node"
	if err := s.Add(ctx, domain.Machine{ID: id, Name: id, State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "gen", BootID: "current", Phase: domain.RuntimeRunning}}); err != nil {
		t.Fatal(err)
	}
	revision, err := s.MachineDesiredRevision(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMachineReconciled(ctx, id, revision); err != nil {
		t.Fatal(err)
	}
	w, err := s.registerWait(ctx, id, "ready", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.removeWait(w)
	probe := domain.ProbeObservation{Kind: "readiness", Status: domain.ProbeHealthy, BootID: "old", ObservedAt: time.Now().UTC()}
	if err := s.SaveProbeObservation(ctx, id, probe); err == nil {
		t.Fatal("accepted previous boot probe")
	}
	probe.BootID = "current"
	probe.Kind = "health"
	if err := s.SaveProbeObservation(ctx, id, probe); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
		t.Fatal("health or stale probe woke readiness waiter")
	default:
	}
	probe.Kind = "readiness"
	probe.Status = domain.ProbeUnhealthy
	if err := s.SaveProbeObservation(ctx, id, probe); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
		t.Fatal("unhealthy readiness woke waiter")
	default:
	}
	probe.Status = domain.ProbeHealthy
	if err := s.SaveProbeObservation(ctx, id, probe); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
		if w.err != nil || w.result.Machine.ReadinessObservation.BootID != "current" {
			t.Fatalf("unexpected readiness result: %+v %v", w.result, w.err)
		}
	default:
		t.Fatal("committed readiness probe did not wake waiter")
	}
}

func TestWaitHoldsHealthyProbeUntilDesiredRevisionAcknowledged(t *testing.T) {
	s := MustNew(t.TempDir())
	defer closeTestResource(t, s)
	ctx := t.Context()
	const id = "node"
	if err := s.Add(ctx, domain.Machine{ID: id, Name: id, State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "gen", BootID: "current", Phase: domain.RuntimeRunning}}); err != nil {
		t.Fatal(err)
	}
	var waits []*machineWait
	for _, state := range []string{"running", "ready"} {
		w, err := s.registerWait(ctx, id, state, "")
		if err != nil {
			t.Fatal(err)
		}
		waits = append(waits, w)
	}
	if err := s.SaveProbeObservation(ctx, id, domain.ProbeObservation{Kind: "readiness", Status: domain.ProbeHealthy, BootID: "current", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, w := range waits {
		select {
		case <-w.done:
			t.Fatalf("probe woke %s before reconcile", w.observed)
		default:
		}
	}
	rev, err := s.MachineDesiredRevision(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMachineReconciled(ctx, id, rev); err != nil {
		t.Fatal(err)
	}
	for _, w := range waits {
		select {
		case <-w.done:
			if w.err != nil || w.result.Machine.ID != id {
				t.Fatalf("wait %s: %+v, %v", w.observed, w.result, w.err)
			}
		default:
			t.Fatalf("ack did not wake %s", w.observed)
		}
	}
}
