// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dpuovs

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestLiveRejectsExecutableOutsideDPUAllowlist(t *testing.T) {
	client := &Live{runner: &recordingRunner{}}
	_, err := client.Run(t.Context(), "sh", "-c", "true")
	var failure *diagnostic.Error
	if !errors.As(err, &failure) || failure.Code != diagnostic.CodeInvalidInput {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "DPU dataplane command is not allowed\n  executable: sh"
	if err.Error() != want {
		t.Fatalf("unexpected diagnostic:\n%s", err)
	}
}

func TestLiveAllowsVXLANFDBCommand(t *testing.T) {
	client := &Live{runner: &recordingRunner{}}
	if _, err := client.Run(t.Context(), "bridge", "fdb", "append",
		"00:00:00:00:00:00", "dev", "nico-vxlan0", "dst", "10.120.0.22"); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestLivePreservesManagedSubprocessFailure(t *testing.T) {
	cause := errors.New("OVS failed")
	client := &Live{runner: &recordingRunner{err: cause}}
	_, err := client.Run(t.Context(), "ovs-vsctl", "list-ports", "br-vpc")
	var failure *diagnostic.Error
	if !errors.As(err, &failure) || failure.Code != diagnostic.CodeUnavailable {
		t.Fatalf("unexpected error: %v", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error does not preserve subprocess failure: %v", err)
	}
	want := "DPU dataplane command failed\n  executable: ovs-vsctl\n  system error: OVS failed"
	if err.Error() != want {
		t.Fatalf("unexpected diagnostic:\n%s", err)
	}
}

type recordingRunner struct {
	err error
}

func (r *recordingRunner) Output(_ context.Context, _ subprocess.Spec) ([]byte, error) {
	return nil, r.err
}
