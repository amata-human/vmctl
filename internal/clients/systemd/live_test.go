// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package systemd

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingRunner struct {
	specs []subprocess.Spec
	err   error
}

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	return r.err
}

func TestLiveUsesUserServiceManager(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	if err := client.ReloadUser(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := client.EnableUser(t.Context(), "vm-daemon.service"); err != nil {
		t.Fatal(err)
	}
	if err := client.RestartUser(t.Context(), "vm-daemon.service"); err != nil {
		t.Fatal(err)
	}
	if err := client.DisableUserNow(t.Context(), "vm-daemon.service"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"--user", "--quiet", "daemon-reload"}, {"--user", "--quiet", "enable", "vm-daemon.service"}, {"--user", "--quiet", "restart", "vm-daemon.service"}, {"--user", "--quiet", "disable", "--now", "vm-daemon.service"}}
	if len(runner.specs) != len(want) {
		t.Fatalf("commands = %d, want %d", len(runner.specs), len(want))
	}
	for index, spec := range runner.specs {
		if spec.Executable != "systemctl" || !reflect.DeepEqual(spec.Arguments, want[index]) {
			t.Fatalf("command %d = %s %#v, want systemctl %#v", index, spec.Executable, spec.Arguments, want[index])
		}
	}
}

func TestLiveClassifiesSystemctlFailure(t *testing.T) {
	cause := errors.New("systemctl failed")
	client := &Live{runner: &recordingRunner{err: cause}}
	err := client.DisableUserNow(t.Context(), "vm-daemon.service")
	var systemdErr *Error
	if !errors.As(err, &systemdErr) || !errors.Is(err, cause) {
		t.Fatalf("error = %v, want typed error wrapping cause", err)
	}
	if systemdErr.Operation != OperationDisableUser || systemdErr.Unit != "vm-daemon.service" {
		t.Fatalf("systemd error = %#v", systemdErr)
	}
}
