// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type powerDeadlineStore struct {
	*state.Store
	operation domain.PowerOperation
}

func (s powerDeadlineStore) PowerOperation(context.Context, string) (domain.PowerOperation, error) {
	return s.operation, nil
}

type deadlineShutdownBackend struct {
	fakeBackend
	deadline time.Time
}

func (b *deadlineShutdownBackend) Stop(ctx context.Context, _ domain.Machine) error {
	b.deadline, _ = ctx.Deadline()
	return context.DeadlineExceeded
}

func TestRestartShutdownRecoveryUsesFreshAttemptAfterOperationDeadline(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineRunning,
		Runtime:    &domain.Runtime{Generation: "original", Phase: domain.RuntimeCleaning},
		BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, PowerOperationID: "power-operation"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-4 * time.Minute)
	runtime := &deadlineShutdownBackend{}
	service := NewMachineService(powerDeadlineStore{Store: store, operation: domain.PowerOperation{
		Status: domain.PowerOperationRunning, Phase: "waiting_shutdown", UpdatedAt: started,
	}}, nil, runtime, nil)
	if _, err := service.shutdownRestartRuntime(t.Context(), machine); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v", err)
	}
	if !runtime.deadline.After(started.Add(service.transitions.config().GracefulShutdownTimeout)) {
		t.Fatalf("expired caller deadline prevented convergence: %s", runtime.deadline)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent == nil {
		t.Fatal("attempt timeout canceled accepted intent")
	}
}
