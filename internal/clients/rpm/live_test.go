// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package rpm

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingRunner struct{ specs []subprocess.Spec }

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	return nil
}
func (r *recordingRunner) Output(_ context.Context, spec subprocess.Spec) ([]byte, error) {
	r.specs = append(r.specs, spec)
	return []byte("Repo-id : crb\nRepo-status : disabled\n"), nil
}

func TestLiveUsesSelectedRPMExecutable(t *testing.T) {
	for _, test := range []struct {
		name           string
		updateArgs     []string
		wantExecutable string
	}{
		{name: "dnf", updateArgs: []string{"makecache", "--refresh"}, wantExecutable: "dnf"},
		{name: "yum", updateArgs: []string{"makecache"}, wantExecutable: "yum"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := &recordingRunner{}
			client := NewLive(test.name, io.Discard, io.Discard)
			client.runner = runner
			client.lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }

			available, err := client.Available()
			if err != nil || !available {
				t.Fatalf("Available() = %v, %v", available, err)
			}
			if err := client.Update(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := client.Install(t.Context(), []string{"qemu-kvm-core", "packer"}); err != nil {
				t.Fatal(err)
			}
			if len(runner.specs) != 2 {
				t.Fatalf("recorded commands = %#v", runner.specs)
			}
			if runner.specs[0].Executable != test.wantExecutable || !reflect.DeepEqual(runner.specs[0].Arguments, test.updateArgs) {
				t.Errorf("update command = %s %#v", runner.specs[0].Executable, runner.specs[0].Arguments)
			}
			if runner.specs[1].Executable != test.wantExecutable || !reflect.DeepEqual(runner.specs[1].Arguments, []string{"install", "-y", "qemu-kvm-core", "packer"}) {
				t.Errorf("install command = %s %#v", runner.specs[1].Executable, runner.specs[1].Arguments)
			}
		})
	}
}

func TestLiveAvailableIgnoresMissingExecutable(t *testing.T) {
	client := NewLive("dnf", io.Discard, io.Discard)
	client.lookPath = func(string) (string, error) { return "", exec.ErrNotFound }

	available, err := client.Available()
	if err != nil || available {
		t.Fatalf("Available() = %v, %v", available, err)
	}
}

func TestLiveCRBStatusAndEnableCommand(t *testing.T) {
	runner := &recordingRunner{}
	client := NewLive("dnf", io.Discard, io.Discard)
	client.runner = runner
	present, enabled, err := client.CRBStatus(t.Context())
	if err != nil || !present || enabled {
		t.Fatalf("CRBStatus() = %t, %t, %v", present, enabled, err)
	}
	if err := client.EnableCRB(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(runner.specs) != 2 || !reflect.DeepEqual(runner.specs[0].Arguments, []string{"repolist", "--all", "-v"}) ||
		!reflect.DeepEqual(runner.specs[1].Arguments, []string{"config-manager", "--set-enabled", "crb"}) {
		t.Fatalf("CRB commands = %#v", runner.specs)
	}
}

func TestLiveWrapsCommandFailure(t *testing.T) {
	cause := errors.New("dnf transaction failed")
	client := NewLive("dnf", io.Discard, io.Discard)
	client.runner = recordingRunnerFunc(func(context.Context, subprocess.Spec) error { return cause })

	err := client.Update(t.Context())
	var typed *Error
	if !errors.As(err, &typed) || !errors.Is(err, cause) || typed.Executable != "dnf" || typed.Operation != "update package metadata" {
		t.Fatalf("Update() error = %#v", err)
	}
}

type recordingRunnerFunc func(context.Context, subprocess.Spec) error

func (f recordingRunnerFunc) Run(ctx context.Context, spec subprocess.Spec) error {
	return f(ctx, spec)
}
func (f recordingRunnerFunc) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	if err := f(ctx, spec); err != nil {
		return nil, err
	}
	return nil, nil
}
