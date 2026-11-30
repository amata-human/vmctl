// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package module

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
func TestLiveLoadsModule(t *testing.T) {
	runner := &recordingRunner{}
	if err := (&Live{runner: runner}).Load(t.Context(), "vhost_vsock"); err != nil {
		t.Fatal(err)
	}
	if runner.spec.Executable != "modprobe" || !reflect.DeepEqual(runner.spec.Arguments, []string{"vhost_vsock"}) {
		t.Fatalf("spec = %#v", runner.spec)
	}
}
func TestLiveReturnsTypedError(t *testing.T) {
	cause := errors.New("denied")
	err := (&Live{runner: &recordingRunner{err: cause}}).Load(t.Context(), "vhost_vsock")
	var typed *Error
	if !errors.As(err, &typed) || typed.Operation != OperationLoad || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}
