// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package subprocess

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
	"github.com/NVIDIA/vmctl/internal/invocation"
)

type rejectingWriter struct{ err error }

func (w rejectingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestRunUsesRequestScopedDirectoryAndEnvironment(t *testing.T) {
	directory := t.TempDir()
	ctx := invocation.WithProcessState(t.Context(), directory, []string{"PATH=" + os.Getenv("PATH"), "REQUEST_VALUE=from-request"})
	output, err := Output(ctx, Spec{
		Operation: "inspect request context", Executable: "sh",
		Arguments: []string{"-c", `printf '%s\n%s\n' "$PWD" "$REQUEST_VALUE"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := directory + "\nfrom-request\n"
	if string(output) != want {
		t.Fatalf("subprocess output = %q, want %q", output, want)
	}
}

func TestRequestEnvironmentControlsDebugOptIn(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "process-debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	ctx := invocation.WithProcessState(t.Context(), t.TempDir(), []string{"PATH=" + os.Getenv("PATH")})
	err := Run(ctx, Spec{Operation: "request failure", Executable: "sh", Arguments: []string{"-c", "exit 7"}})
	var failure *Failure
	if !errors.As(err, &failure) || failure.LogPath != "" {
		t.Fatalf("request failure = %#v, %v; want no process-environment debug artifact", failure, err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("process debug directory was used by request: %v", err)
	}
}

func TestFailureWritesOwnerOnlyDebugLog(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	secret := "VM_DEBUG_CANARY=do-not-log"
	err := Run(t.Context(), Spec{
		Operation: "test failure", Executable: "sh", Arguments: []string{"-c", "printf stdout; printf stderr >&2; exit 7"},
		Environment: []string{secret},
	})
	var failure *Failure
	if !errors.As(err, &failure) || failure.LogPath == "" || failure.LogProblem != "" {
		t.Fatalf("failure = %#v, err = %v", failure, err)
	}
	info, err := os.Stat(directory)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode = %v, err = %v", info.Mode().Perm(), err)
	}
	info, err = os.Stat(failure.LogPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("log mode = %v, err = %v", info.Mode().Perm(), err)
	}
	data, err := os.ReadFile(failure.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"operation: test failure", "executable: sh", `arguments: ["-c","printf stdout; printf stderr >&2; exit 7"]`,
		"exit status: 7", "output encoding: utf-8", "stdout", "stderr",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("log missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, secret) || strings.Contains(text, "do-not-log") {
		t.Fatalf("log contains environment secret: %s", text)
	}
}

func TestDebugPermissionsIgnoreCallerUmask(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	previous := syscall.Umask(0o777)
	defer syscall.Umask(previous)
	err := Run(t.Context(), Spec{Operation: "umask failure", Executable: "sh", Arguments: []string{"-c", "exit 1"}})
	var failure *Failure
	if !errors.As(err, &failure) || failure.LogPath == "" {
		t.Fatal(err)
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	logInfo, err := os.Stat(failure.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o700 || logInfo.Mode().Perm() != 0o600 {
		t.Fatalf("directory/log modes = %o/%o", directoryInfo.Mode().Perm(), logInfo.Mode().Perm())
	}
}

func TestUnsetAndSuccessfulCommandsCreateNoLogs(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, "")
	err := Run(t.Context(), Spec{Operation: "test failure", Executable: "sh", Arguments: []string{"-c", "exit 1"}})
	var failure *Failure
	if !errors.As(err, &failure) || failure.LogPath != "" || failure.LogProblem != "" {
		t.Fatalf("failure = %#v", failure)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unset directory stat = %v", err)
	}

	t.Setenv(DebugDirectoryEnvironment, directory)
	if err := Run(t.Context(), Spec{Operation: "test success", Executable: "sh", Arguments: []string{"-c", "exit 0"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful command created debug directory: %v", err)
	}
}

func TestRunPassesStdinWithoutWritingItToDebugLogs(t *testing.T) {
	secret := "stdin-canary-do-not-log"
	if err := Run(t.Context(), Spec{
		Operation: "test stdin", Executable: "sh",
		Arguments:   []string{"-c", `IFS= read -r value && test "$value" = "$EXPECTED"`},
		Environment: []string{"EXPECTED=" + secret}, Stdin: strings.NewReader(secret + "\n"),
	}); err != nil {
		t.Fatal(err)
	}

	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	err := Run(t.Context(), Spec{
		Operation: "test stdin failure", Executable: "sh",
		Arguments: []string{"-c", "IFS= read -r value; exit 7"},
		Stdin:     strings.NewReader(secret + "\n"),
	})
	var failure *Failure
	if !errors.As(err, &failure) || failure.LogPath == "" {
		t.Fatalf("failure = %#v, err = %v", failure, err)
	}
	data, err := os.ReadFile(failure.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatalf("debug log contains stdin: %s", data)
	}
}

func TestFailurePreservesOutputCopyError(t *testing.T) {
	cause := errors.New("output stream closed")
	err := Run(t.Context(), Spec{
		Operation: "test output failure", Executable: "sh", Arguments: []string{"-c", "printf output"},
		Stdout: rejectingWriter{err: cause},
	})
	var failure *Failure
	// The forwarding failure can cancel the process before or after its normal
	// exit. Either outcome must preserve the original output error.
	if !errors.As(err, &failure) || !errors.Is(err, cause) {
		t.Fatalf("failure = %#v, error = %v", failure, err)
	}
}

func TestFailureRecordsExitSignal(t *testing.T) {
	err := Run(t.Context(), Spec{
		Operation: "test signal failure", Executable: "sh", Arguments: []string{"-c", "kill -TERM $$"},
	})
	var failure *Failure
	if !errors.As(err, &failure) || failure.ExitSignal != syscall.SIGTERM || failure.ProcessSucceeded {
		t.Fatalf("failure = %#v, error = %v", failure, err)
	}
}

func TestManagedOperationAllowsAcronyms(t *testing.T) {
	if err := Run(t.Context(), Spec{
		Operation: "delete TAP interface", Executable: "sh", Arguments: []string{"-c", "exit 0"},
	}); err != nil {
		t.Fatalf("Run() error = %v, want acronym-bearing operation to be valid", err)
	}
}

func TestUnsafeDebugDirectoryDoesNotReplaceCommandFailure(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "debug")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv(DebugDirectoryEnvironment, link)
	err := Run(t.Context(), Spec{Operation: "test failure", Executable: "sh", Arguments: []string{"-c", "exit 9"}})
	var failure *Failure
	if !errors.As(err, &failure) || failure.LogPath != "" || failure.LogProblem != "debug directory path contains a symbolic link" {
		t.Fatalf("failure = %#v, err = %v", failure, err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 9 || failure.LogErr == nil || !errors.Is(err, internalerrors.ErrInformational) {
		t.Fatalf("cause chain lost command or log error: %v", err)
	}
}

func TestDebugDirectoryRejectsWrongTypeAndPermissions(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name    string
		prepare func(string) error
		problem string
	}{
		{name: "file", prepare: func(path string) error { return os.WriteFile(path, nil, 0o600) }, problem: "debug directory path contains a non-directory"},
		{name: "open permissions", prepare: func(path string) error { return os.Mkdir(path, 0o755) }, problem: "debug directory permissions are not 0700"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(root, strings.ReplaceAll(test.name, " ", "-"))
			if err := test.prepare(path); err != nil {
				t.Fatal(err)
			}
			t.Setenv(DebugDirectoryEnvironment, path)
			err := Run(t.Context(), Spec{Operation: "test failure", Executable: "sh", Arguments: []string{"-c", "exit 4"}})
			var failure *Failure
			if !errors.As(err, &failure) || failure.LogProblem != test.problem || failure.LogPath != "" {
				t.Fatalf("failure = %#v", failure)
			}
		})
	}
}

func TestRelativeDebugDirectoryProducesRelativeArtifactPath(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv(DebugDirectoryEnvironment, filepath.Join(".state", "debug"))
	err := Run(t.Context(), Spec{Operation: "relative failure", Executable: "sh", Arguments: []string{"-c", "exit 2"}})
	var failure *Failure
	if !errors.As(err, &failure) || filepath.IsAbs(failure.LogPath) || !strings.HasPrefix(failure.LogPath, filepath.Join(".state", "debug")) {
		t.Fatalf("relative failure = %#v", failure)
	}
	if _, err := os.Stat(failure.LogPath); err != nil {
		t.Fatal(err)
	}
}

func TestMissingExecutableAndTimeoutAreLogged(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)

	err := Run(t.Context(), Spec{Operation: "missing command", Executable: filepath.Join(t.TempDir(), "absent")})
	var missing *Failure
	if !errors.As(err, &missing) || missing.LogPath == "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing failure = %#v, %v", missing, err)
	}
	data, err := os.ReadFile(missing.LogPath)
	if err != nil || !strings.Contains(string(data), "exit status: unavailable") || !strings.Contains(string(data), "start error:") {
		t.Fatalf("missing log = %q, %v", data, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err = Run(ctx, Spec{Operation: "timeout command", Executable: "sleep", Arguments: []string{"5"}})
	var timedOut *Failure
	if !errors.As(err, &timedOut) || timedOut.LogPath == "" || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("timeout failure = %#v, %v", timedOut, err)
	}
	data, err = os.ReadFile(timedOut.LogPath)
	if err != nil || !strings.Contains(string(data), "exit signal: killed") {
		t.Fatalf("timeout log = %q, %v", data, err)
	}
}

func TestFailureCapturePreservesStreaming(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	var stdout, stderr bytes.Buffer
	err := Run(t.Context(), Spec{
		Operation: "stream failure", Executable: "sh", Arguments: []string{"-c", "printf out; printf err >&2; exit 1"},
		Stdout: &stdout, Stderr: &stderr,
	})
	if err == nil || stdout.String() != "out" || stderr.String() != "err" {
		t.Fatalf("streamed stdout/stderr/error = %q, %q, %v", stdout.String(), stderr.String(), err)
	}
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
	data, readErr := os.ReadFile(failure.LogPath)
	if text := string(data); readErr != nil || !strings.Contains(text, "out") || !strings.Contains(text, "err") {
		t.Fatalf("captured log = %q, %v", data, readErr)
	}
}

func TestInvalidUTF8OutputIsBase64Encoded(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	err := Run(t.Context(), Spec{Operation: "binary failure", Executable: "sh", Arguments: []string{"-c", "printf '\\377'; exit 1"}})
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(failure.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(data); !strings.Contains(text, "output encoding: base64") || !strings.HasSuffix(text, base64.StdEncoding.EncodeToString([]byte{0xff})) {
		t.Fatalf("binary log = %q", text)
	}
}

func TestInvalidUTF8ArgumentIsRecoverablyEncoded(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	err := Run(t.Context(), Spec{Operation: "binary argument", Executable: "sh", Arguments: []string{"-c", "exit 1", string([]byte{0xff})}})
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
	data, readErr := os.ReadFile(failure.LogPath)
	if text := string(data); readErr != nil || !strings.Contains(text, "arguments encoding: base64-json") || !strings.Contains(text, base64.StdEncoding.EncodeToString([]byte{0xff})) {
		t.Fatalf("argument log = %q, %v", data, readErr)
	}
}

func TestConcurrentFailuresAllocateUniqueLogs(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(DebugDirectoryEnvironment, directory)
	const count = 12
	paths := make(chan string, count)
	errorsByRun := make(chan error, count)
	var group sync.WaitGroup
	for range count {
		group.Add(1)
		go func() {
			defer group.Done()
			err := Run(t.Context(), Spec{Operation: "parallel failure", Executable: "sh", Arguments: []string{"-c", "exit 1"}})
			var failure *Failure
			if !errors.As(err, &failure) || failure.LogPath == "" {
				errorsByRun <- err
				return
			}
			paths <- failure.LogPath
		}()
	}
	group.Wait()
	close(paths)
	close(errorsByRun)
	for err := range errorsByRun {
		t.Fatalf("concurrent failure = %v", err)
	}
	unique := map[string]bool{}
	for path := range paths {
		unique[path] = true
	}
	if len(unique) != count {
		t.Fatalf("unique paths = %d, want %d", len(unique), count)
	}
}

func TestOutputReturnsSuccessfulStdout(t *testing.T) {
	t.Setenv(DebugDirectoryEnvironment, "")
	data, err := Output(t.Context(), Spec{Operation: "test output", Executable: "sh", Arguments: []string{"-c", "printf result"}})
	if err != nil || string(data) != "result" {
		t.Fatalf("Output = %q, %v", data, err)
	}
}
