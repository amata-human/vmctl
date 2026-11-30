// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type cancelingStackRuntime struct {
	*recordingRuntime
	cancel context.CancelFunc
}

func (r cancelingStackRuntime) CreateMachine(ctx context.Context, machine ResolvedMachine) (domain.Machine, error) {
	created, err := r.recordingRuntime.CreateMachine(ctx, machine)
	r.cancel()
	return created, err
}

func TestStackUpDoesNotCreateNextMachineAfterCancellation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runtime := cancelingStackRuntime{recordingRuntime: &recordingRuntime{}, cancel: cancel}
	service := deterministicStackService(store, runtime, "first-id", "second-id")
	config := Config{Name: "cancel-test", VMs: map[string]VMConfig{"first": {}, "second": {}}}
	targets, err := service.ResolveUp(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{
		"first":  resolvedStackMachine("first-id", "first", config.Name, ""),
		"second": resolvedStackMachine("second-id", "second", config.Name, ""),
	}}
	if _, err := service.Up(ctx, config, targets, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("stack cancellation error = %v", err)
	}
	if want := []string{"create-machine:first"}; !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %v, want %v", runtime.events, want)
	}
}

type cleanupContextRuntime struct {
	*recordingRuntime
	t *testing.T
}

func (r cleanupContextRuntime) DestroyMachine(ctx context.Context, target string) (domain.Machine, error) {
	if err := ctx.Err(); err != nil {
		return domain.Machine{}, err
	}
	if _, bounded := ctx.Deadline(); !bounded {
		r.t.Fatal("stack cleanup has no deadline")
	}
	return r.recordingRuntime.DestroyMachine(ctx, target)
}

func TestCanceledStackCleansIncompleteMachineWithBoundedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runtime := cleanupContextRuntime{recordingRuntime: &recordingRuntime{}, t: t}
	if err := cleanupNewStackMachine(ctx, runtime, "incomplete", context.Canceled); err != context.Canceled {
		t.Fatalf("cleanup error = %v, want original cancellation", err)
	}
	if want := []string{"destroy-machine:incomplete"}; !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events = %v, want %v", runtime.events, want)
	}
}
