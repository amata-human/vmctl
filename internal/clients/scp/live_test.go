// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package scp

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/invocation"
)

type recordingRunner struct {
	spec   processSpec
	result processResult
	err    error
}

func (r *recordingRunner) Run(_ context.Context, spec processSpec) (processResult, error) {
	r.spec = spec
	return r.result, r.err
}

func TestLiveCopiesToMachineOverVsock(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	client := &Live{stdout: io.Discard, stderr: io.Discard, runner: runner}
	request := Request{
		VMExecutable: "/opt/vm tools/vm", IdentityPath: "/state/identity",
		MachineID: "abcdef", VsockCID: 42, User: "ubuntu",
		LocalPath: "/work/source", GuestPath: "tmp/target", Direction: ToMachine,
	}
	if err := client.Copy(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.spec.arguments, " ")
	for _, want := range []string{
		"-B -r -p", "-i /state/identity", "UserKnownHostsFile=/dev/null",
		"StrictHostKeyChecking=no", "LogLevel=ERROR",
		"ProxyCommand='/opt/vm tools/vm' _vsock-connect 42 22",
		"/work/source ubuntu@vm-abcdef:/tmp/target",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SCP args missing %q: %s", want, joined)
		}
	}
	if runner.spec.stdout != io.Discard || runner.spec.stderr != io.Discard {
		t.Fatalf("process streams = %#v", runner.spec)
	}
}

func TestLiveVerifiesHostKeysAgainstManagedKnownHosts(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	client := &Live{stdout: io.Discard, stderr: io.Discard, runner: runner}
	request := Request{
		VMExecutable: "/opt/vm", IdentityPath: "/state/identity", KnownHostsPath: "/state/identity.known_hosts",
		MachineID: "abcdef", VsockCID: 42, User: "ubuntu",
		LocalPath: "/work/source", GuestPath: "/tmp/target", Direction: ToMachine,
	}
	if err := client.Copy(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.spec.arguments, " ")
	for _, want := range []string{"UserKnownHostsFile=/state/identity.known_hosts", "GlobalKnownHostsFile=/dev/null", "StrictHostKeyChecking=yes", "LogLevel=ERROR", "ProxyCommand='/opt/vm' _vsock-connect 42 22"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SCP args missing %q: %s", want, joined)
		}
	}
	for _, unwanted := range []string{"UserKnownHostsFile=/dev/null", "StrictHostKeyChecking=no"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("SCP args contain %q with managed known hosts: %s", unwanted, joined)
		}
	}
}

func TestLiveCopiesFromMachineAndPreservesAbsoluteGuestPath(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	client := &Live{runner: runner}
	request := Request{
		VMExecutable: "/usr/bin/vm", IdentityPath: "/state/identity",
		MachineID: "abcdef", VsockCID: 42, User: "vm",
		LocalPath: "/work/target", GuestPath: "/var/log/app.log", Direction: FromMachine,
	}
	if err := client.Copy(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	got := runner.spec.arguments[len(runner.spec.arguments)-2:]
	want := []string{"vm@vm-abcdef:/var/log/app.log", "/work/target"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("SCP operands = %#v, want %#v", got, want)
	}
}

func TestLivePassesRequestProcessStateToSCP(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	client := &Live{runner: runner}
	directory := t.TempDir()
	environment := []string{"PATH=/request/bin", "REQUEST_MARKER=one"}
	ctx := invocation.WithProcessState(t.Context(), directory, environment)
	if err := client.Copy(ctx, Request{}); err != nil {
		t.Fatal(err)
	}
	if runner.spec.directory != directory {
		t.Fatalf("SCP directory = %q, want %q", runner.spec.directory, directory)
	}
	if strings.Join(runner.spec.environment, "\x00") != strings.Join(environment, "\x00") {
		t.Fatalf("SCP environment = %#v, want %#v", runner.spec.environment, environment)
	}
}

func TestLiveClassifiesStartAndExitFailures(t *testing.T) {
	missing := &Live{runner: &recordingRunner{err: exec.ErrNotFound}}
	if err := missing.Copy(t.Context(), Request{}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("missing executable error = %v, want ErrNotInstalled", err)
	}

	cause := errors.New("exit status 19")
	exited := &Live{runner: &recordingRunner{result: processResult{exited: true, exitCode: 19}, err: cause}}
	err := exited.Copy(t.Context(), Request{})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 19 || !errors.Is(err, cause) {
		t.Fatalf("exit error = %v, exit = %#v", err, exit)
	}

	other := errors.New("fork failed")
	started := &Live{runner: &recordingRunner{err: other}}
	var start *StartError
	if err := started.Copy(t.Context(), Request{}); !errors.As(err, &start) || !errors.Is(err, other) {
		t.Fatalf("start error = %v", err)
	}

	if errors.Is((&StartError{Cause: os.ErrPermission}), ErrNotInstalled) {
		t.Fatal("permission failure classified as missing executable")
	}
}
