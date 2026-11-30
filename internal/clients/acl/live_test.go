// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package acl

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
	specs  []subprocess.Spec
	output []byte
	err    error
	runs   int
}

type cancelingRunner struct {
	cancel context.CancelFunc
	err    error
}

func (r cancelingRunner) Run(context.Context, subprocess.Spec) error {
	r.cancel()
	return r.err
}

func (r cancelingRunner) Output(context.Context, subprocess.Spec) ([]byte, error) {
	return nil, r.err
}

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.runs++
	r.specs = append(r.specs, spec)
	return r.err
}
func (r *recordingRunner) Output(_ context.Context, spec subprocess.Spec) ([]byte, error) {
	r.runs++
	r.specs = append(r.specs, spec)
	return append([]byte(nil), r.output...), r.err
}
func TestLiveGrantsReadWrite(t *testing.T) {
	runner := &recordingRunner{output: []byte("user::rw-\nuser:1000:rw-\ngroup::rw-\nmask::rw-\nother::---\n")}
	if err := (&Live{runner: runner}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm", "/dev/vhost-vsock"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"-m", "u:1000:rw", "/dev/kvm", "/dev/vhost-vsock"}
	if len(runner.specs) != 3 || runner.specs[0].Executable != "setfacl" || !reflect.DeepEqual(runner.specs[0].Arguments, want) || !reflect.DeepEqual(runner.specs[0].Environment, []string{"LC_ALL=C"}) {
		t.Fatalf("specs = %#v", runner.specs)
	}
	for i, path := range []string{"/dev/kvm", "/dev/vhost-vsock"} {
		spec := runner.specs[i+1]
		wantArguments := []string{"--absolute-names", "--numeric", "--omit-header", path}
		if spec.Executable != "getfacl" || !reflect.DeepEqual(spec.Arguments, wantArguments) || !reflect.DeepEqual(spec.Environment, []string{"LC_ALL=C"}) {
			t.Fatalf("verification spec = %#v", spec)
		}
	}
}

func TestLiveRejectsIneffectiveReadWriteGrant(t *testing.T) {
	runner := &recordingRunner{output: []byte("user::rw-\nuser:1000:rw-\ngroup::rw-\nmask::r--\nother::---\n")}

	err := (&Live{runner: runner}).GrantReadWrite(t.Context(), 1000, []string{"/dev/vhost-vsock"})

	var typed *Error
	if !errors.As(err, &typed) || typed.Operation != OperationVerifyReadWrite || !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "does not grant effective read-write access") {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}
func TestLiveReturnsTypedError(t *testing.T) {
	cause := errors.New("denied")
	err := (&Live{runner: &recordingRunner{err: cause}}).GrantReadWrite(t.Context(), 1000, nil)
	var typed *Error
	if !errors.As(err, &typed) || typed.Operation != OperationGrantReadWrite || !errors.Is(err, ErrFailure) || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestLiveClassifiesCanceledContextBeforeEffect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runner := &recordingRunner{}

	err := (&Live{runner: runner}).GrantReadWrite(ctx, 1000, []string{"/dev/kvm"})

	var typed *Error
	if !errors.As(err, &typed) || typed.Started || !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
	if runner.runs != 0 {
		t.Fatalf("runner calls = %d, want 0", runner.runs)
	}
}

func TestLiveClassifiesCancellationAfterExecutionStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cause := errors.New("signal: killed")

	err := (&Live{runner: cancelingRunner{cancel: cancel, err: cause}}).GrantReadWrite(ctx, 1000, []string{"/dev/kvm"})

	var typed *Error
	if !errors.As(err, &typed) || !typed.Started || !errors.Is(err, ErrContextCanceled) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestLiveClassifiesExecutableLookupErrors(t *testing.T) {
	tests := []struct {
		name     string
		cause    error
		sentinel error
	}{
		{name: "not found", cause: exec.ErrNotFound, sentinel: ErrExecutableNotFound},
		{name: "removed before execution", cause: fs.ErrNotExist, sentinel: ErrExecutableNotFound},
		{name: "unsafe path", cause: exec.ErrDot, sentinel: ErrInvalidInstallation},
		{name: "permission denied", cause: fs.ErrPermission, sentinel: ErrInvalidInstallation},
		{name: "invalid executable format", cause: syscall.ENOEXEC, sentinel: ErrInvalidInstallation},
		{name: "executable symlink loop", cause: syscall.ELOOP, sentinel: ErrInvalidInstallation},
		{name: "executable path too long", cause: syscall.ENAMETOOLONG, sentinel: ErrInvalidInstallation},
		{name: "executable path component is not directory", cause: syscall.ENOTDIR, sentinel: ErrInvalidInstallation},
		{name: "process limit", cause: syscall.EAGAIN, sentinel: ErrResourceExhausted},
		{name: "memory exhausted", cause: syscall.ENOMEM, sentinel: ErrResourceExhausted},
		{name: "process file descriptors exhausted", cause: syscall.EMFILE, sentinel: ErrResourceExhausted},
		{name: "system file descriptors exhausted", cause: syscall.ENFILE, sentinel: ErrResourceExhausted},
		{name: "input output failure", cause: syscall.EIO, sentinel: ErrLocalResource},
		{name: "stale handle", cause: syscall.ESTALE, sentinel: ErrLocalResource},
		{name: "argument list too long", cause: syscall.E2BIG, sentinel: ErrFailure},
		{name: "invalid process argument", cause: syscall.EINVAL, sentinel: ErrFailure},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (&Live{runner: &recordingRunner{err: test.cause}}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})
			var typed *Error
			if !errors.As(err, &typed) || !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestLiveMarksBusyExecutableAsRetryableLocalResource(t *testing.T) {
	err := (&Live{runner: &recordingRunner{err: syscall.ETXTBSY}}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})
	var typed *Error
	if !errors.As(err, &typed) || typed.Reason != "the setfacl executable is temporarily busy" || !errors.Is(err, ErrLocalResource) || !errors.Is(err, ErrRetry) || !errors.Is(err, syscall.ETXTBSY) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}

func TestLiveClassifiesExternalSignalAsRetryable(t *testing.T) {
	for _, signal := range []syscall.Signal{
		syscall.SIGHUP, syscall.SIGINT, syscall.SIGKILL, syscall.SIGTERM,
		syscall.SIGABRT, syscall.SIGBUS, syscall.SIGILL, syscall.SIGSEGV,
	} {
		cause := &subprocess.Failure{Err: errors.New("signal: " + signal.String()), ExitSignal: signal}
		err := (&Live{runner: &recordingRunner{err: cause}}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})
		var typed *Error
		if !errors.As(err, &typed) || !typed.Started || typed.Reason == "" || !errors.Is(err, ErrRetry) || !errors.Is(err, cause) {
			t.Fatalf("signal = %v, error = %v, typed = %#v", signal, err, typed)
		}
	}
}

func TestLiveClassifiesUnrecognizedSetfaclOutputAsFailure(t *testing.T) {
	outputs := []string{
		"setfacl: /dev/kvm: No such file or directory\n",
		"setfacl: Option -m: Invalid argument near character 1\n",
		"setfacl: /dev/kvm: Read-only file system\n",
		"setfacl: /dev/kvm: Not a directory\n",
		"setfacl: /dev/kvm: Too many levels of symbolic links\n",
		"setfacl: /dev/kvm: File name too long\n",
	}
	for _, output := range outputs {
		cause := &subprocess.Failure{Err: errors.New("exit status 1"), Output: output}
		err := (&Live{runner: &recordingRunner{err: cause}}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})
		var typed *Error
		if !errors.As(err, &typed) || !errors.Is(err, ErrFailure) || !errors.Is(err, cause) {
			t.Fatalf("output = %q, error = %v, typed = %#v", output, err, typed)
		}
	}
}

func TestLiveClassifiesSetfaclOutput(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		sentinel error
	}{
		{name: "permission denied", output: "setfacl: /dev/kvm: Permission denied\n", sentinel: ErrPermissionDenied},
		{name: "operation not permitted", output: "setfacl: /dev/kvm: Operation not permitted\n", sentinel: ErrPermissionDenied},
		{name: "operation not supported", output: "setfacl: /dev/kvm: Operation not supported\n", sentinel: ErrOperationNotSupported},
		{name: "no space", output: "setfacl: /dev/kvm: No space left on device\n", sentinel: ErrResourceExhausted},
		{name: "quota", output: "setfacl: /dev/kvm: Disk quota exceeded\n", sentinel: ErrResourceExhausted},
		{name: "input output failure", output: "setfacl: /dev/kvm: Input/output error\n", sentinel: ErrLocalResource},
		{name: "stale handle", output: "setfacl: /dev/kvm: Stale file handle\n", sentinel: ErrLocalResource},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cause := &subprocess.Failure{Err: errors.New("exit status 1"), Output: test.output}
			err := (&Live{runner: &recordingRunner{err: cause}}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})
			var typed *Error
			if !errors.As(err, &typed) || !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !strings.Contains(err.Error(), strings.TrimSpace(test.output)) {
				t.Fatalf("error = %v, typed = %#v", err, typed)
			}
		})
	}
}

func TestLiveClassifiesReportingFailureAfterSuccessfulSetfaclAsInformational(t *testing.T) {
	cause := &subprocess.Failure{Err: errors.New("output stream closed"), ProcessSucceeded: true}

	err := (&Live{runner: &recordingRunner{err: cause}}).GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})

	var typed *Error
	if !errors.As(err, &typed) || !typed.Started || !errors.Is(err, ErrInformational) || !errors.Is(err, cause) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
}
