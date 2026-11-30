// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ssh

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/subprocess"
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

func TestLiveOpensInteractiveSessionOverVsock(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	stdin := strings.NewReader("input")
	client := &Live{stdin: stdin, stdout: io.Discard, stderr: io.Discard, runner: runner}
	request := SessionRequest{VMExecutable: "/opt/vm tools/vm", IdentityPath: "/state/identity", MachineID: "abcdef", VsockCID: 42, User: "ubuntu"}
	if err := client.Open(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.spec.arguments, " ")
	for _, want := range []string{"-i /state/identity", "UserKnownHostsFile=/dev/null", "StrictHostKeyChecking=no", "LogLevel=ERROR", "ProxyCommand='/opt/vm tools/vm' _vsock-connect 42 22", "ubuntu@vm-abcdef", "-t"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SSH args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "BatchMode=yes") || runner.spec.stdin != stdin || runner.spec.stdout != io.Discard || runner.spec.stderr != io.Discard {
		t.Fatalf("interactive process spec = %#v", runner.spec)
	}
}

func TestLiveVerifiesHostKeysAgainstManagedKnownHosts(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	client := &Live{stdout: io.Discard, stderr: io.Discard, runner: runner}
	request := SessionRequest{VMExecutable: "/opt/vm", IdentityPath: "/state/identity", KnownHostsPath: "/state/identity.known_hosts", MachineID: "abcdef", VsockCID: 42, User: "ubuntu", Command: []string{"true"}}
	if _, err := client.Run(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.spec.arguments, " ")
	for _, want := range []string{"UserKnownHostsFile=/state/identity.known_hosts", "GlobalKnownHostsFile=/dev/null", "StrictHostKeyChecking=yes", "LogLevel=ERROR", "BatchMode=yes"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SSH args missing %q: %s", want, joined)
		}
	}
	for _, unwanted := range []string{"UserKnownHostsFile=/dev/null", "StrictHostKeyChecking=no"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("SSH args contain %q with managed known hosts: %s", unwanted, joined)
		}
	}
}

func TestLivePassesRequestProcessStateToSSH(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true}}
	client := &Live{runner: runner}
	directory := t.TempDir()
	environment := []string{"PATH=/request/bin", "REQUEST_MARKER=one"}
	ctx := invocation.WithProcessState(t.Context(), directory, environment)
	if _, err := client.Run(ctx, SessionRequest{}); err != nil {
		t.Fatal(err)
	}
	if runner.spec.directory != directory {
		t.Fatalf("SSH directory = %q, want %q", runner.spec.directory, directory)
	}
	if strings.Join(runner.spec.environment, "\x00") != strings.Join(environment, "\x00") {
		t.Fatalf("SSH environment = %#v, want %#v", runner.spec.environment, environment)
	}
}

func TestLiveRunsQuotedBatchCommand(t *testing.T) {
	runner := &recordingRunner{result: processResult{exited: true, exitCode: 23}, err: errors.New("exit status 23")}
	client := &Live{runner: runner}
	request := SessionRequest{
		VMExecutable: "/usr/bin/vm", IdentityPath: "/state/identity",
		MachineID: "abcdef", VsockCID: 42, User: "ubuntu",
		Command: []string{"printf", "%s\\n", "two words", "it's literal", "$HOME"},
	}
	result, err := client.Run(t.Context(), request)
	if err != nil || result.ExitCode != 23 {
		t.Fatalf("Run = %#v, %v", result, err)
	}
	joined := strings.Join(runner.spec.arguments, " ")
	if !strings.Contains(joined, "BatchMode=yes") {
		t.Fatalf("SSH args missing batch mode: %s", joined)
	}
	if got, want := runner.spec.arguments[len(runner.spec.arguments)-1], `'printf' '%s\n' 'two words' 'it'\''s literal' '$HOME'`; got != want {
		t.Fatalf("remote command = %q, want %q", got, want)
	}
	for _, argument := range runner.spec.arguments {
		if argument == "-t" {
			t.Fatal("batch command unexpectedly allocated a TTY")
		}
	}
}

func TestLiveReturnsInteractiveExitCode(t *testing.T) {
	cause := errors.New("exit status 19")
	client := &Live{runner: &recordingRunner{result: processResult{exited: true, exitCode: 19}, err: cause}}
	err := client.Open(t.Context(), SessionRequest{})
	var exit *ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 19 || !errors.Is(err, cause) {
		t.Fatalf("error = %v, exit = %#v", err, exit)
	}
}

func TestLiveInteractiveFailureNeverCreatesDebugArtifact(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(subprocess.DebugDirectoryEnvironment, directory)
	t.Setenv("PATH", t.TempDir())
	err := NewLive(nil, io.Discard, io.Discard).Open(t.Context(), SessionRequest{})
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("error = %v, want ErrNotInstalled", err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interactive SSH created debug directory: %v", err)
	}
}
