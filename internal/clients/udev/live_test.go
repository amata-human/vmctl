// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package udev

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingRunner struct {
	spec subprocess.Spec
	err  error
}

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.spec = spec
	return r.err
}
func TestLiveReloadsRules(t *testing.T) {
	runner := &recordingRunner{}
	if err := (&Live{runner: runner}).ReloadRules(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runner.spec.Executable != "udevadm" || !reflect.DeepEqual(runner.spec.Arguments, []string{"control", "--reload-rules"}) {
		t.Fatalf("spec = %#v", runner.spec)
	}
}
func TestLiveWaitsForEventsToSettle(t *testing.T) {
	runner := &recordingRunner{}
	if err := (&Live{runner: runner}).Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runner.spec.Executable != "udevadm" || !reflect.DeepEqual(runner.spec.Arguments, []string{"settle", "--timeout=30"}) {
		t.Fatalf("spec = %#v", runner.spec)
	}
}
func TestLiveReturnsTypedError(t *testing.T) {
	cause := errors.New("denied")
	err := (&Live{runner: &recordingRunner{err: cause}}).ReloadRules(t.Context())
	var typed *Error
	if !errors.As(err, &typed) || typed.Operation != OperationReloadRules || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestLiveSettleReturnsTypedError(t *testing.T) {
	cause := errors.New("timed out")
	err := (&Live{runner: &recordingRunner{err: cause}}).Settle(t.Context())
	var typed *Error
	if !errors.As(err, &typed) || typed.Operation != OperationSettle || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}
