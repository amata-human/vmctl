// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package action

import (
	"context"
	"errors"
	"testing"
)

type testController struct {
	before error
	after  error
	seen   []string
}

func (c *testController) Before(_ context.Context, description string) error {
	c.seen = append(c.seen, "before:"+description)
	return c.before
}

func (c *testController) After(_ context.Context, description string, _ Outcome) error {
	c.seen = append(c.seen, "after:"+description)
	return c.after
}

func TestRecoveryDoCanFailBeforeEffect(t *testing.T) {
	injected := errors.New("injected before")
	controller := &testController{before: injected}
	calls := 0
	err := Do(WithController(t.Context(), controller), "run test effect", func() error {
		calls++
		return nil
	})
	if calls != 0 || !errors.Is(err, injected) {
		t.Fatalf("Do() = %v after %d calls", err, calls)
	}
	if len(controller.seen) != 1 || controller.seen[0] != "before:run test effect" {
		t.Fatalf("events = %#v", controller.seen)
	}
}

func TestRecoveryDoCanFailAfterEffect(t *testing.T) {
	injected := errors.New("injected after")
	controller := &testController{after: injected}
	calls := 0
	err := Do(WithController(t.Context(), controller), "run test effect", func() error {
		calls++
		return nil
	})
	if calls != 1 || !errors.Is(err, injected) {
		t.Fatalf("Do() = %v after %d calls", err, calls)
	}
	if len(controller.seen) != 2 || controller.seen[1] != "after:run test effect" {
		t.Fatalf("events = %#v", controller.seen)
	}
}

func TestRecoveryDoValueReturnsCompletedValueAfterInjectedError(t *testing.T) {
	injected := errors.New("acknowledgement lost")
	controller := &testController{after: injected}
	value, err := DoValue(WithController(t.Context(), controller), "produce test value", func() (string, error) {
		return "completed", nil
	})
	if value != "completed" || !errors.Is(err, injected) {
		t.Fatalf("DoValue() = %q, %v", value, err)
	}
}

func TestRecoveryDoRequiresDescriptionBeforeControllerOrEffect(t *testing.T) {
	controller := &testController{}
	calls := 0
	err := Do(WithController(t.Context(), controller), "\t", func() error {
		calls++
		return nil
	})
	if !errors.Is(err, ErrDescriptionRequired) || calls != 0 || len(controller.seen) != 0 {
		t.Fatalf("Do() = %v after %d calls with events %#v", err, calls, controller.seen)
	}
}
