// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package apparmor

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingRunner struct {
	spec subprocess.Spec
	err  error
	runs int
}

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.runs++
	r.spec = spec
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
func TestLiveReloadsProfile(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	if err := client.Reload(t.Context(), "/etc/apparmor.d/vm"); err != nil {
		t.Fatal(err)
	}
	want := []string{"-r", "/etc/apparmor.d/vm"}
	if runner.spec.Executable != "apparmor_parser" || !reflect.DeepEqual(runner.spec.Arguments, want) || !reflect.DeepEqual(runner.spec.Environment, []string{"LC_ALL=C"}) {
		t.Fatalf("spec = %#v", runner.spec)
	}
}
func TestLiveReturnsTypedError(t *testing.T) {
	cause := errors.New("denied")
	err := (&Live{runner: &recordingRunner{err: cause}}).Reload(t.Context(), "/profile")
	var typed *Error
	if !errors.As(err, &typed) || typed.Operation != OperationReload || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestAvailableClassifiesLookupErrors(t *testing.T) {
	tests := []struct {
		name     string
		cause    error
		sentinel error
	}{
		{name: "not found", cause: exec.ErrNotFound, sentinel: ErrExecutableNotFound},
		{name: "removed", cause: fs.ErrNotExist, sentinel: ErrExecutableNotFound},
		{name: "unsafe path", cause: exec.ErrDot, sentinel: ErrInvalidInstallation},
		{name: "permission denied", cause: fs.ErrPermission, sentinel: ErrInvalidInstallation},
		{name: "symlink loop", cause: syscall.ELOOP, sentinel: ErrInvalidInstallation},
		{name: "path too long", cause: syscall.ENAMETOOLONG, sentinel: ErrInvalidInstallation},
		{name: "invalid path component", cause: syscall.ENOTDIR, sentinel: ErrInvalidInstallation},
		{name: "process limit", cause: syscall.EAGAIN, sentinel: ErrResourceExhausted},
		{name: "memory exhausted", cause: syscall.ENOMEM, sentinel: ErrResourceExhausted},
		{name: "process file descriptors exhausted", cause: syscall.EMFILE, sentinel: ErrResourceExhausted},
		{name: "system file descriptors exhausted", cause: syscall.ENFILE, sentinel: ErrResourceExhausted},
		{name: "input output failure", cause: syscall.EIO, sentinel: ErrLocalResource},
		{name: "stale handle", cause: syscall.ESTALE, sentinel: ErrLocalResource},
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

func TestReloadClassifiesInstallationErrors(t *testing.T) {
	causes := []error{exec.ErrNotFound, fs.ErrNotExist, exec.ErrDot, fs.ErrPermission, syscall.ENOEXEC, syscall.ELOOP, syscall.ENAMETOOLONG, syscall.ENOTDIR}
	for _, cause := range causes {
		err := (&Live{runner: &recordingRunner{err: cause}}).Reload(t.Context(), "/profile")
		var typed *Error
		if !errors.As(err, &typed) || !errors.Is(err, ErrInvalidInstallation) || !errors.Is(err, cause) {
			t.Fatalf("cause = %v, error = %v, typed = %#v", cause, err, typed)
		}
	}
}

func TestReloadClassifiesSharedCLIInvocationErrors(t *testing.T) {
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
			err := (&Live{runner: &recordingRunner{err: test.cause}}).Reload(t.Context(), "/profile")
			var typed *Error
			if !errors.As(err, &typed) || !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestReloadMarksBusyExecutableAsRetryableLocalResource(t *testing.T) {
	err := (&Live{runner: &recordingRunner{err: syscall.ETXTBSY}}).Reload(t.Context(), "/profile")
	var typed *Error
	if !errors.As(err, &typed) || typed.Reason != "the apparmor_parser executable is temporarily busy" || !errors.Is(err, ErrLocalResource) || !errors.Is(err, ErrRetry) || !errors.Is(err, syscall.ETXTBSY) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestReloadClassifiesExternalSignalAsRetryable(t *testing.T) {
	for _, signal := range []syscall.Signal{
		syscall.SIGHUP, syscall.SIGINT, syscall.SIGKILL, syscall.SIGTERM,
		syscall.SIGABRT, syscall.SIGBUS, syscall.SIGILL, syscall.SIGSEGV,
	} {
		cause := &subprocess.Failure{Err: errors.New("signal: " + signal.String()), ExitSignal: signal}
		err := (&Live{runner: &recordingRunner{err: cause}}).Reload(t.Context(), "/profile")
		var typed *Error
		if !errors.As(err, &typed) || !typed.Started || typed.Reason != "the apparmor_parser process ended with "+cause.Err.Error() || !errors.Is(err, ErrRetry) || !errors.Is(err, cause) {
			t.Fatalf("signal = %v, error = %v, typed = %#v", signal, err, typed)
		}
	}
}

func TestReloadClassifiesAppArmorParserOutput(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		sentinel error
	}{
		{
			name:     "permission denied",
			output:   "AppArmor parser error: Could not open '/sys/kernel/security/apparmor/.load': Permission denied\n",
			sentinel: ErrPermissionDenied,
		},
		{
			name:     "operation not permitted",
			output:   "AppArmor parser error: Unable to replace profile: Operation not permitted\n",
			sentinel: ErrPermissionDenied,
		},
		{
			name:     "operation not supported",
			output:   "AppArmor parser error: Unable to replace profile: Operation not supported\n",
			sentinel: ErrOperationNotSupported,
		},
		{
			name:     "no space",
			output:   "AppArmor parser error: Unable to replace profile: No space left on device\n",
			sentinel: ErrResourceExhausted,
		},
		{
			name:     "quota",
			output:   "AppArmor parser error: Unable to replace profile: Disk quota exceeded\n",
			sentinel: ErrResourceExhausted,
		},
		{
			name:     "input output failure",
			output:   "AppArmor parser error: Unable to read profile: Input/output error\n",
			sentinel: ErrLocalResource,
		},
		{
			name:     "stale handle",
			output:   "AppArmor parser error: Unable to read profile: Stale file handle\n",
			sentinel: ErrLocalResource,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cause := &subprocess.Failure{Err: errors.New("exit status 1"), Output: test.output}
			err := (&Live{runner: &recordingRunner{err: cause}}).Reload(t.Context(), "/profile")
			var typed *Error
			if !errors.As(err, &typed) || !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !strings.Contains(err.Error(), strings.TrimSpace(test.output)) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestReloadClassifiesGeneratedProfileErrorsAsInternalFailure(t *testing.T) {
	for _, output := range []string{
		"AppArmor parser error for /etc/apparmor.d/vm-dev in profile /etc/apparmor.d/vm-dev at line 12: syntax error, unexpected TOK_END_OF_RULE\n",
		"File /etc/apparmor.d/vm-dev not found, skipping...\n",
	} {
		cause := &subprocess.Failure{Err: errors.New("exit status 1"), Output: output}
		err := (&Live{runner: &recordingRunner{err: cause}}).Reload(t.Context(), "/etc/apparmor.d/vm-dev")
		var typed *Error
		if !errors.As(err, &typed) || !errors.Is(err, ErrFailure) || !errors.Is(err, cause) || !strings.Contains(err.Error(), strings.TrimSpace(output)) {
			t.Fatalf("output = %q, error = %v, typed = %#v", output, err, typed)
		}
	}
}

func TestReloadClassifiesReportingFailureAfterSuccessfulParserAsInformational(t *testing.T) {
	cause := &subprocess.Failure{Err: errors.New("output stream closed"), ProcessSucceeded: true}

	err := (&Live{runner: &recordingRunner{err: cause}}).Reload(t.Context(), "/profile")

	var typed *Error
	if !errors.As(err, &typed) || !typed.Started || !errors.Is(err, ErrInformational) || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestReloadClassifiesContextCancellationByExecutionStage(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		runner := &recordingRunner{}
		err := (&Live{runner: runner}).Reload(ctx, "/profile")
		var typed *Error
		if !errors.As(err, &typed) || typed.Started || runner.runs != 0 || !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, typed = %#v, runs = %d", err, typed, runner.runs)
		}
	})
	t.Run("after start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cause := errors.New("signal: killed")
		err := (&Live{runner: cancelingRunner{cancel: cancel, err: cause}}).Reload(ctx, "/profile")
		var typed *Error
		if !errors.As(err, &typed) || !typed.Started || !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Fatalf("error = %v, typed = %#v", err, typed)
		}
	})
}
