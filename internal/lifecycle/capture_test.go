// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"testing"
)

func TestCaptureHoldsMachineClaimThroughPublication(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "capture-node", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, nil)
	failure := errors.New("publication failed")
	_, err := service.WithCaptureMachine(t.Context(), "node", func(machine domain.Machine) (domain.Image, error) {
		release, acquired, err := store.TryClaimMachineOperation(t.Context(), machine.ID)
		if err != nil {
			return domain.Image{}, err
		}
		if acquired {
			return domain.Image{}, errors.Join(errors.New("capture did not hold claim"), release())
		}
		return domain.Image{}, failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("capture: %v", err)
	}
	release, acquired, err := store.TryClaimMachineOperation(t.Context(), "capture-node")
	if err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("claim leaked after failed capture")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureRejectsStoppedMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "capture-node", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, nil)
	_, err := service.WithCaptureMachine(context.Background(), "node", func(domain.Machine) (domain.Image, error) {
		t.Error("captured stopped machine")
		return domain.Image{}, nil
	})
	const want = "image capture requires a running or frozen machine\n  machine: node"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v want=%q", err, want)
	}
}
