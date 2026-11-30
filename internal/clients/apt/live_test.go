// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package apt

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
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

type cancelingRunner struct {
	cancel context.CancelFunc
	err    error
}

func (r cancelingRunner) Run(context.Context, subprocess.Spec) error {
	r.cancel()
	return r.err
}

func TestAvailableClassifiesMissingOrInvalidAptGetAsUnsupportedOS(t *testing.T) {
	causes := []error{
		exec.ErrNotFound, fs.ErrNotExist, exec.ErrDot, fs.ErrPermission,
		syscall.ELOOP, syscall.ENAMETOOLONG, syscall.ENOTDIR,
	}
	for _, cause := range causes {
		available, err := (&Live{lookPath: func(string) (string, error) { return "", cause }}).Available()
		var typed *Error
		if available || !errors.As(err, &typed) || typed.Operation != OperationAvailable || !errors.Is(err, ErrOperationNotSupported) || !errors.Is(err, cause) {
			t.Fatalf("cause = %v, available = %v, error = %v, typed = %#v", cause, available, err, typed)
		}
	}
}

func TestAvailableClassifiesLookupResourceFailures(t *testing.T) {
	tests := []struct {
		name     string
		cause    error
		sentinel error
	}{
		{name: "process limit", cause: syscall.EAGAIN, sentinel: ErrResourceExhausted},
		{name: "memory exhausted", cause: syscall.ENOMEM, sentinel: ErrResourceExhausted},
		{name: "process file descriptors exhausted", cause: syscall.EMFILE, sentinel: ErrResourceExhausted},
		{name: "system file descriptors exhausted", cause: syscall.ENFILE, sentinel: ErrResourceExhausted},
		{name: "input output failure", cause: syscall.EIO, sentinel: ErrLocalResource},
		{name: "stale handle", cause: syscall.ESTALE, sentinel: ErrLocalResource},
		{name: "unexpected lookup failure", cause: syscall.EINVAL, sentinel: ErrFailure},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			available, err := (&Live{lookPath: func(string) (string, error) { return "", test.cause }}).Available()
			var typed *Error
			if available || !errors.As(err, &typed) || typed.Operation != OperationAvailable || !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) {
				t.Fatalf("available = %v, error = %v, typed = %#v", available, err, typed)
			}
		})
	}
}

func TestRunClassifiesContextCancellationByExecutionStage(t *testing.T) {
	operations := []struct {
		name      string
		operation Operation
		run       func(*Live, context.Context) error
	}{
		{name: "update", operation: OperationUpdate, run: func(client *Live, ctx context.Context) error { return client.Update(ctx) }},
		{name: "install", operation: OperationInstall, run: func(client *Live, ctx context.Context) error { return client.Install(ctx, []string{"qemu-utils"}) }},
	}
	for _, operation := range operations {
		t.Run(operation.name+" before start", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			runner := &recordingRunner{}

			err := operation.run(&Live{runner: runner}, ctx)

			var typed *Error
			if !errors.As(err, &typed) || typed.Operation != operation.operation || typed.Started || len(runner.specs) != 0 || !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, typed = %#v, specs = %#v", err, typed, runner.specs)
			}
		})
		t.Run(operation.name+" after start", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cause := errors.New("signal: killed")

			err := operation.run(&Live{runner: cancelingRunner{cancel: cancel, err: cause}}, ctx)

			var typed *Error
			if !errors.As(err, &typed) || typed.Operation != operation.operation || !typed.Started || !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestLiveConstructsUpdateAndInstall(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	if err := client.Update(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := client.Install(t.Context(), []string{"qemu-utils", "iproute2"}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"update"}, {"install", "-y", "qemu-utils", "iproute2"}}
	if len(runner.specs) != 2 {
		t.Fatalf("specs = %#v", runner.specs)
	}
	for index, spec := range runner.specs {
		if spec.Executable != "apt-get" || !reflect.DeepEqual(spec.Arguments, want[index]) ||
			!reflect.DeepEqual(spec.Environment, []string{"DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}) {
			t.Fatalf("spec %d = %#v", index, spec)
		}
	}
}

func TestRunClassifiesSharedCLIInvocationErrors(t *testing.T) {
	tests := []struct {
		name     string
		cause    error
		sentinel error
	}{
		{name: "process limit", cause: syscall.EAGAIN, sentinel: ErrResourceExhausted},
		{name: "memory exhausted", cause: syscall.ENOMEM, sentinel: ErrResourceExhausted},
		{name: "process file descriptors exhausted", cause: syscall.EMFILE, sentinel: ErrResourceExhausted},
		{name: "system file descriptors exhausted", cause: syscall.ENFILE, sentinel: ErrResourceExhausted},
		{name: "input output failure", cause: syscall.EIO, sentinel: ErrLocalResource},
		{name: "stale handle", cause: syscall.ESTALE, sentinel: ErrLocalResource},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (&Live{runner: &recordingRunner{err: test.cause}}).Update(t.Context())
			var typed *Error
			if !errors.As(err, &typed) || !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestRunClassifiesAptOutput(t *testing.T) {
	tests := []struct {
		name      string
		operation Operation
		output    string
		sentinel  error
	}{
		{
			name: "update lock held", operation: OperationUpdate,
			output:   "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 1234 (apt-get)\n",
			sentinel: ErrRetry,
		},
		{
			name: "install frontend lock held", operation: OperationInstall,
			output:   "E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?\n",
			sentinel: ErrRetry,
		},
		{
			name: "DNS failure", operation: OperationUpdate,
			output:   "W: Failed to fetch http://archive.ubuntu.com/ubuntu/dists/noble/InRelease  Temporary failure resolving 'archive.ubuntu.com'\n",
			sentinel: ErrNetworkUnavailable,
		},
		{
			name: "connection failure", operation: OperationInstall,
			output:   "E: Failed to fetch http://archive.ubuntu.com/pkg.deb  Could not connect to archive.ubuntu.com:80 (Connection refused)\n",
			sentinel: ErrNetworkUnavailable,
		},
		{
			name: "package state recovery required", operation: OperationInstall,
			output:   "E: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.\n",
			sentinel: ErrPackageStateRecoveryRequired,
		},
		{
			name: "repository has no release file", operation: OperationUpdate,
			output:   "E: The repository 'http://example.invalid stable Release' does not have a Release file.\n",
			sentinel: ErrRepositoryConfiguration,
		},
		{
			name: "repository signing key missing", operation: OperationUpdate,
			output:   "W: GPG error: http://example.invalid stable InRelease: The following signatures couldn't be verified because the public key is not available: NO_PUBKEY 0123456789ABCDEF\n",
			sentinel: ErrRepositoryConfiguration,
		},
		{
			name: "required package unavailable", operation: OperationInstall,
			output:   "E: Package 'qemu-utils' has no installation candidate\n",
			sentinel: ErrOperationNotSupported,
		},
		{
			name: "required package not found", operation: OperationInstall,
			output:   "E: Unable to locate package qemu-utils\n",
			sentinel: ErrOperationNotSupported,
		},
		{
			name: "broken dependencies", operation: OperationInstall,
			output:   "E: Unmet dependencies. Try 'apt --fix-broken install' with no packages (or specify a solution).\n",
			sentinel: ErrDependencyResolution,
		},
		{
			name: "held broken packages", operation: OperationInstall,
			output:   "E: Unable to correct problems, you have held broken packages.\n",
			sentinel: ErrDependencyResolution,
		},
		{
			name: "permission denied", operation: OperationUpdate,
			output:   "E: Could not open lock file /var/lib/apt/lists/lock - open (13: Permission denied)\n",
			sentinel: ErrPermissionDenied,
		},
		{
			name: "operation not permitted", operation: OperationInstall,
			output:   "dpkg: error: unable to access the dpkg database directory /var/lib/dpkg: Operation not permitted\n",
			sentinel: ErrPermissionDenied,
		},
		{
			name: "read only package state", operation: OperationInstall,
			output:   "dpkg: error: unable to create new file '/var/lib/dpkg/status-new': Read-only file system\n",
			sentinel: ErrOperationNotSupported,
		},
		{
			name: "storage exhausted", operation: OperationInstall,
			output:   "dpkg: error: unable to create '/var/lib/dpkg/updates/tmp.i': No space left on device\n",
			sentinel: ErrResourceExhausted,
		},
		{
			name: "quota exhausted", operation: OperationInstall,
			output:   "dpkg: error: unable to create '/var/lib/dpkg/updates/tmp.i': Disk quota exceeded\n",
			sentinel: ErrResourceExhausted,
		},
		{
			name: "input output failure", operation: OperationUpdate,
			output:   "E: Failed to write temporary state file: Input/output error\n",
			sentinel: ErrLocalResource,
		},
		{
			name: "stale file handle", operation: OperationUpdate,
			output:   "E: Failed to read package lists: Stale file handle\n",
			sentinel: ErrLocalResource,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cause := &subprocess.Failure{Err: errors.New("exit status 100"), Output: test.output}
			client := &Live{runner: &recordingRunner{err: cause}}
			var err error
			if test.operation == OperationUpdate {
				err = client.Update(t.Context())
			} else {
				err = client.Install(t.Context(), []string{"qemu-utils"})
			}
			var typed *Error
			if !errors.As(err, &typed) || !typed.Started || typed.Operation != test.operation || typed.Reason != strings.TrimSpace(test.output) || !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !strings.Contains(err.Error(), strings.TrimSpace(test.output)) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestRunMarksBusyExecutableAsRetryableLocalResource(t *testing.T) {
	err := (&Live{runner: &recordingRunner{err: syscall.ETXTBSY}}).Update(t.Context())
	var typed *Error
	if !errors.As(err, &typed) || typed.Reason != "the apt-get executable is temporarily busy" || !errors.Is(err, ErrLocalResource) || !errors.Is(err, ErrRetry) || !errors.Is(err, syscall.ETXTBSY) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestRunClassifiesExternalSignalAsRetryable(t *testing.T) {
	for _, signal := range []syscall.Signal{
		syscall.SIGHUP, syscall.SIGINT, syscall.SIGKILL, syscall.SIGTERM,
		syscall.SIGABRT, syscall.SIGBUS, syscall.SIGILL, syscall.SIGSEGV,
	} {
		cause := &subprocess.Failure{Err: errors.New("signal: " + signal.String()), ExitSignal: signal}
		err := (&Live{runner: &recordingRunner{err: cause}}).Install(t.Context(), []string{"qemu-utils"})
		var typed *Error
		if !errors.As(err, &typed) || !typed.Started || typed.Reason != "the apt-get process ended with "+cause.Err.Error() || !errors.Is(err, ErrRetry) || !errors.Is(err, cause) {
			t.Fatalf("signal = %v, error = %v, typed = %#v", signal, err, typed)
		}
	}
}

func TestRunClassifiesReportingFailureAfterSuccessfulAptAsInformational(t *testing.T) {
	operations := []struct {
		name      string
		operation Operation
		run       func(*Live) error
	}{
		{name: "update", operation: OperationUpdate, run: func(client *Live) error { return client.Update(t.Context()) }},
		{name: "install", operation: OperationInstall, run: func(client *Live) error { return client.Install(t.Context(), []string{"qemu-utils"}) }},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			cause := &subprocess.Failure{Err: errors.New("output stream closed"), ProcessSucceeded: true}

			err := operation.run(&Live{runner: &recordingRunner{err: cause}})

			var typed *Error
			if !errors.As(err, &typed) || typed.Operation != operation.operation || !typed.Started || !errors.Is(err, ErrInformational) || !errors.Is(err, cause) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestRunClassifiesUnrecognizedAptFailuresAsExternalToolFailure(t *testing.T) {
	t.Run("maintainer script", func(t *testing.T) {
		output := "dpkg: error processing package qemu-system-x86 (--configure): installed qemu-system-x86 package post-installation script subprocess returned error exit status 1\n"
		cause := &subprocess.Failure{Err: errors.New("exit status 100"), Output: output}

		err := (&Live{runner: &recordingRunner{err: cause}}).Install(t.Context(), []string{"qemu-system-x86"})

		var typed *Error
		if !errors.As(err, &typed) || !typed.Started || typed.Reason != strings.TrimSpace(output) || !errors.Is(err, ErrExternalToolFailure) || !errors.Is(err, cause) || !strings.Contains(err.Error(), strings.TrimSpace(output)) {
			t.Fatalf("error = %v, typed = %#v", err, typed)
		}
	})

	t.Run("no output", func(t *testing.T) {
		cause := errors.New("unrecognized apt failure")

		err := (&Live{runner: &recordingRunner{err: cause}}).Update(t.Context())

		var typed *Error
		if !errors.As(err, &typed) || typed.Started || typed.Reason != "" || !errors.Is(err, ErrExternalToolFailure) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, typed = %#v", err, typed)
		}
	})
}

func TestRunClassifiesAptExecutableRaceAsUnsupportedOS(t *testing.T) {
	causes := []error{exec.ErrNotFound, fs.ErrNotExist, exec.ErrDot, fs.ErrPermission, syscall.ENOEXEC, syscall.ELOOP, syscall.ENAMETOOLONG, syscall.ENOTDIR}
	for _, cause := range causes {
		err := (&Live{runner: &recordingRunner{err: cause}}).Update(t.Context())
		var typed *Error
		if !errors.As(err, &typed) || !errors.Is(err, ErrOperationNotSupported) || !errors.Is(err, cause) {
			t.Fatalf("cause = %v, error = %v, typed = %#v", cause, err, typed)
		}
	}
}

func TestLiveFailurePreservesDebugArtifact(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(subprocess.DebugDirectoryEnvironment, directory)
	t.Setenv("PATH", t.TempDir())
	err := NewLive(nil, nil).Update(t.Context())
	var typed *Error
	var failure *subprocess.Failure
	if !errors.As(err, &typed) || typed.Operation != OperationUpdate || !errors.As(err, &failure) || failure.LogPath == "" {
		t.Fatalf("error = %v, typed = %#v, failure = %#v", err, typed, failure)
	}
	data, readErr := os.ReadFile(failure.LogPath)
	if readErr != nil || !strings.Contains(string(data), "operation: update host package metadata") {
		t.Fatalf("debug log = %q, %v", data, readErr)
	}
}
