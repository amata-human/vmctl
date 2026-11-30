// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestLiveRunsConfiguredVirshCompatibleExecutable(t *testing.T) {
	runner := &recordingRunner{output: []byte("running\n")}
	client := &Live{executable: "/usr/local/libexec/vm-bmc-virsh", runner: runner}

	output, err := client.Run(t.Context(), "--connect", "vm:///system", "domstate", "power-target")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(output), "running\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
	want := subprocess.Spec{
		Operation:  "run virsh command",
		Executable: "/usr/local/libexec/vm-bmc-virsh",
		Arguments:  []string{"--connect", "vm:///system", "domstate", "power-target"},
	}
	if !reflect.DeepEqual(runner.spec, want) {
		t.Fatalf("spec = %#v, want %#v", runner.spec, want)
	}
}

func TestLiveClassifiesAndPreservesCommandFailure(t *testing.T) {
	cause := errors.New("shim failed")
	client := &Live{
		executable: "/usr/local/libexec/vm-bmc-virsh",
		runner:     &recordingRunner{err: cause},
	}

	_, err := client.Run(t.Context(), "reset", "power-target")
	var failure *diagnostic.Error
	if !errors.As(err, &failure) || failure.Code != diagnostic.CodeUnavailable {
		t.Fatalf("unexpected error: %v", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error does not preserve subprocess failure: %v", err)
	}
	want := "virsh-compatible command failed\n" +
		"  executable: /usr/local/libexec/vm-bmc-virsh\n" +
		"  system error: shim failed"
	if err.Error() != want {
		t.Fatalf("unexpected diagnostic:\n%s", err)
	}
}

type recordingRunner struct {
	spec   subprocess.Spec
	output []byte
	err    error
}

func (runner *recordingRunner) Output(_ context.Context, spec subprocess.Spec) ([]byte, error) {
	runner.spec = spec
	return runner.output, runner.err
}
