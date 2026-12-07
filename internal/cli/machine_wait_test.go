// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/NVIDIA/vmctl/internal/state"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestWaitCommandRoutesConditionAndWritesSnapshot(t *testing.T) {
	var out, errs bytes.Buffer
	command := NewWithRuntimeFactory(&out, &errs, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: scope.StateDir, Machines: app.MachineService{Wait: func(ctx context.Context, target, observed, op string) (domain.MachineWaitResult, error) {
			if _, ok := ctx.Deadline(); !ok || target != "node" || observed != "ready" || op != "" {
				t.Fatalf("wait arguments: %q %q %q", target, observed, op)
			}
			return domain.MachineWaitResult{Machine: &domain.Machine{Name: target}}, nil
		}}, Close: func() error { return nil }}, nil
	})
	if code := command.Run(t.Context(), []string{"wait", "node", "--observed", "ready", "--timeout", "5s"}); code != 0 {
		t.Fatalf("exit %d: %s", code, &errs)
	}
	var m domain.Machine
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Name != "node" {
		t.Fatalf("result %s: %v", &out, err)
	}
}

func TestWaitCommandDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		code    int
		message string
	}{
		{[]string{"node"}, 2, "vm: machine wait requires one machine, one condition, and a positive timeout\n  hint: use vm wait <machine> --observed running or vm wait <machine> --operation <id>\n"},
		{[]string{"node", "--observed", "up"}, 2, "vm: unknown machine wait condition\n  observed: up\n  hint: choose running, stopped, frozen, or ready\n"},
		{[]string{"node", "--observed", "running", "--timeout", "1s"}, 1, "vm: timed out waiting for machine\n  machine: node\n  timeout: 1s\n  system error: context deadline exceeded\n"},
	} {
		var out, errs bytes.Buffer
		command := NewWithRuntimeFactory(&out, &errs, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
			return app.Runtime{StateDir: scope.StateDir, Machines: app.MachineService{Wait: func(context.Context, string, string, string) (domain.MachineWaitResult, error) {
				return domain.MachineWaitResult{}, context.DeadlineExceeded
			}}, Close: func() error { return nil }}, nil
		})
		code := command.Run(t.Context(), append([]string{"wait"}, tc.args...))
		if code != tc.code || errs.String() != tc.message {
			t.Errorf("%v exit %d, stderr %q", tc.args, code, errs.String())
		}
	}
}

func TestWaitCLIReceivesSavedReadinessWithoutPeriodicReconcile(t *testing.T) {
	ctx := t.Context()
	store := state.MustNew(t.TempDir())
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	machine := domain.Machine{ID: "node", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "gen", BootID: "boot", Phase: domain.RuntimeRunning}}
	if err := store.Add(ctx, machine); err != nil {
		t.Fatal(err)
	}
	revision, err := store.MachineDesiredRevision(ctx, machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordMachineReconciled(ctx, machine.ID, revision); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var out, errs bytes.Buffer
	cmd := NewWithRuntimeFactory(&out, &errs, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: scope.StateDir, Machines: app.MachineService{Wait: func(ctx context.Context, target, observed, op string) (domain.MachineWaitResult, error) {
			close(started)
			return store.WaitMachine(ctx, target, observed, op)
		}}, Close: func() error { return nil }}, nil
	})
	done := make(chan int, 1)
	go func() { done <- cmd.Run(ctx, []string{"wait", "node", "--observed", "ready", "--timeout", "5s"}) }()
	select {
	case <-started:
	case code := <-done:
		t.Fatalf("wait returned before attachment: %d %s", code, &errs)
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not attach")
	}
	if err := store.SaveProbeObservation(ctx, machine.ID, domain.ProbeObservation{Kind: "readiness", BootID: "boot", Status: domain.ProbeHealthy, ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 0 {
		t.Fatalf("wait failed: %d %s", code, &errs)
	}
	var result domain.Machine
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != machine.ID || result.ReadinessObservation == nil || result.ReadinessObservation.Status != domain.ProbeHealthy {
		t.Fatalf("unexpected snapshot %+v", result)
	}
}
func TestInspectNoWaitUsesSavedSnapshot(t *testing.T) {
	var out, errs bytes.Buffer
	cmd := NewWithRuntimeFactory(&out, &errs, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: scope.StateDir, Machines: app.MachineService{InspectExact: func(_ context.Context, r app.MachineTargetRequest) (app.MachineResponse, error) {
			return app.MachineResponse{Machine: domain.Machine{Name: r.Target}}, nil
		}}, Close: func() error { return nil }}, nil
	})
	if code := cmd.Run(t.Context(), []string{"inspect", "node", "--no-wait"}); code != 0 {
		t.Fatalf("exit %d: %s", code, &errs)
	}
	var m domain.Machine
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Name != "node" {
		t.Fatalf("result %s err=%v", &out, err)
	}
}
