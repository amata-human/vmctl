// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package recoverymatrix

import (
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/action"
)

func TestControllerDiscoversNestedPlanAndInjectsByOccurrence(t *testing.T) {
	injected := errors.New("after second action")
	controller := NewInjector(Injection{Occurrence: 2, Phase: After, Err: injected})
	ctx := action.WithController(t.Context(), controller)
	err := action.Do(ctx, "outer mutation", func() error {
		return action.Do(ctx, "inner mutation", func() error { return nil })
	})
	if !errors.Is(err, injected) {
		t.Fatalf("Do() error = %v", err)
	}
	if want := []string{"outer mutation", "inner mutation"}; !reflect.DeepEqual(controller.Plan(), want) {
		t.Fatalf("plan = %#v, want %#v", controller.Plan(), want)
	}
	events := controller.Events()
	if len(events) != 4 || events[2].Occurrence != 2 || events[2].Phase != After || events[3].Occurrence != 1 {
		t.Fatalf("events = %#v", events)
	}
}

func TestMaximumDiscoveryDepthIsThree(t *testing.T) {
	if MaximumDiscoveryDepth != 3 {
		t.Fatalf("MaximumDiscoveryDepth = %d", MaximumDiscoveryDepth)
	}
}

func TestPathInjectorReproducesParentFailureAndInjectsCleanup(t *testing.T) {
	controller := NewPathInjector([]Injection{
		{Occurrence: 1, Phase: After},
		{Occurrence: 2, Phase: Before},
	})
	ctx := action.WithController(t.Context(), controller)
	err := action.Do(ctx, "publish state", func() error { return nil })
	if !errors.Is(err, ErrInjected) {
		t.Fatalf("publish error = %v", err)
	}
	cleanupErr := action.Do(ctx, "roll back state", func() error { return nil })
	if !errors.Is(cleanupErr, ErrInjected) {
		t.Fatalf("rollback error = %v", cleanupErr)
	}
	if want := []string{"publish state", "roll back state"}; !reflect.DeepEqual(controller.Plan(), want) {
		t.Fatalf("plan = %#v, want %#v", controller.Plan(), want)
	}
}
