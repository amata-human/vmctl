// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package subprocess

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/commandlog"
	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/processgroup"
)

const DebugDirectoryEnvironment = "VM_SUBCOMMAND_DEBUG_DIR"

const (
	maximumCapturedOutput = 16 << 20
)

var operationPattern = regexp.MustCompile(`^[A-Za-z0-9]+(?:[ -][A-Za-z0-9]+)*$`)

// Spec describes one managed, non-interactive subprocess. Environment entries
// are passed to the child but are intentionally never included in debug logs.
type Spec struct {
	Operation   string
	Executable  string
	Arguments   []string
	Directory   string
	Environment []string
	ExtraFiles  []*os.File
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	// CaptureOutput includes stdout in the bounded failure detail even when no
	// debug directory is configured. Use only for non-interactive tool output.
	CaptureOutput bool
}

// Failure preserves the subprocess error and any independent debug-log write
// failure. Its Error method deliberately returns only the subprocess error.
type Failure struct {
	Err              error
	Output           string
	ProcessSucceeded bool
	ExitSignal       syscall.Signal
	LogPath          string
	LogProblem       string
	LogErr           error
}

func (f *Failure) Error() string {
	if f == nil || f.Err == nil {
		return "subprocess failed"
	}
	return f.Err.Error()
}

func (f *Failure) Unwrap() []error {
	if f == nil {
		return nil
	}
	result := []error{f.Err}
	if f.LogErr != nil {
		result = append(result, errors.Join(internalerrors.ErrInformational, f.LogErr))
	}
	return result
}

func (f *Failure) DebugLogPath() string {
	if f == nil {
		return ""
	}
	return f.LogPath
}

func (f *Failure) DebugLogProblem() string {
	if f == nil {
		return ""
	}
	return f.LogProblem
}

func (f *Failure) DebugOutput() string {
	if f == nil {
		return ""
	}
	return f.Output
}

// Run executes a managed subprocess. Successful commands never create debug
// artifacts. Failed commands create one only when VM_SUBCOMMAND_DEBUG_DIR is
// nonempty and safe.
func Run(ctx context.Context, spec Spec) error {
	_, err := execute(ctx, spec, false)
	return err
}

// Output is Run with captured stdout returned on success. Stderr participates
// in a debug artifact on failure but is never mixed into successful output.
func Output(ctx context.Context, spec Spec) ([]byte, error) {
	return execute(ctx, spec, true)
}

func execute(ctx context.Context, spec Spec, returnOutput bool) ([]byte, error) {
	if !operationPattern.MatchString(spec.Operation) {
		return nil, fmt.Errorf("invalid managed subprocess operation")
	}
	baseEnvironment, scopedEnvironment := invocation.Environ(ctx)
	debugDirectory := os.Getenv(DebugDirectoryEnvironment)
	if scopedEnvironment {
		debugDirectory, _ = lookupEnvironment(baseEnvironment, DebugDirectoryEnvironment)
	}
	captureDebug := debugDirectory != ""
	bundle := commandlog.FailureBundleFromContext(ctx)
	if spec.Directory == "" {
		if directory, ok := invocation.Directory(ctx); ok {
			spec.Directory = directory
		}
	}

	commandCtx, cancelCommand := context.WithCancelCause(ctx)
	defer cancelCommand(nil)
	command := exec.CommandContext(commandCtx, spec.Executable, spec.Arguments...) // #nosec G204 -- this package is the audited argv-based subprocess boundary and never invokes a shell
	processgroup.ConfigureCancellation(command)
	command.Dir = spec.Directory
	command.ExtraFiles = spec.ExtraFiles
	command.Stdin = spec.Stdin
	if scopedEnvironment || len(spec.Environment) != 0 {
		if !scopedEnvironment {
			baseEnvironment = os.Environ()
		}
		command.Env = append(baseEnvironment, spec.Environment...)
	}
	if bundle != nil {
		bundle.AddEnvironment(command.Environ())
	}

	var stdout bytes.Buffer
	combined := commandlog.NewBuffer(maximumCapturedOutput)
	stdoutWriters := make([]io.Writer, 0, 3)
	// Capture before forwarding so output-writer errors cannot hide the last
	// available diagnostic record.
	if captureDebug || spec.CaptureOutput || bundle != nil {
		stdoutWriters = append(stdoutWriters, combined)
	}
	if returnOutput {
		stdoutWriters = append(stdoutWriters, &stdout)
	}
	if spec.Stdout != nil {
		stdoutWriters = append(stdoutWriters, forwardingWriter{output: spec.Stdout, failed: cancelCommand})
	}

	stderrWriters := make([]io.Writer, 0, 2)
	stderrWriters = append(stderrWriters, combined)
	if spec.Stderr != nil {
		stderrWriters = append(stderrWriters, forwardingWriter{output: spec.Stderr, failed: cancelCommand})
	}

	started := time.Now().UTC()
	processErr := runWithOwnedOutput(command, joinedWriter(stdoutWriters), joinedWriter(stderrWriters), cancelCommand)
	finished := time.Now().UTC()
	// A copy failure can otherwise leave a quiet child running indefinitely.
	// Keep that original error even when terminating the child produces a
	// different process error, and retain any caller cancellation cause.
	err := processErr
	if cause := context.Cause(commandCtx); cause != nil && !errors.Is(err, cause) {
		err = errors.Join(cause, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		err = errors.Join(err, ctxErr)
	}
	if bundle != nil {
		bundle.Record(commandRecord(spec), started, finished, command.ProcessState, combined.Snapshot(), err)
	}
	if err == nil {
		return stdout.Bytes(), nil
	}
	failure := &Failure{Err: err, Output: string(combined.Snapshot().Data), ProcessSucceeded: command.ProcessState != nil && command.ProcessState.Success()}
	if command.ProcessState != nil {
		if status, ok := command.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			failure.ExitSignal = status.Signal()
		}
	}
	if captureDebug {
		path, problem, logErr := commandlog.WriteDebugLog(debugDirectory, commandRecord(spec), started, finished, command.ProcessState, combined.Snapshot(), err)
		failure.LogPath, failure.LogProblem, failure.LogErr = path, problem, logErr
	}
	return nil, failure
}

// runWithOwnedOutput drains both output pipes before Wait reaps the process.
// The unreaped leader reserves its process-group ID while descendants may still
// own those pipes. CommandContext therefore remains able to cancel the group
// after its leader exits, without signaling a subsequently reused group ID.
func runWithOwnedOutput(command *exec.Cmd, stdout, stderr io.Writer, cancel context.CancelCauseFunc) (returnErr error) {
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open subprocess standard output pipe: %w", err)
	}
	defer func() {
		returnErr = errors.Join(returnErr, closeOutputPipes(stdoutReader, stdoutWriter))
	}()
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open subprocess standard error pipe: %w", err)
	}
	defer func() {
		returnErr = errors.Join(returnErr, closeOutputPipes(stderrReader, stderrWriter))
	}()
	command.Stdout, command.Stderr = stdoutWriter, stderrWriter
	if err := command.Start(); err != nil {
		return err
	}
	closeErr := closeOutputPipes(stdoutWriter, stderrWriter)
	if closeErr != nil {
		cancel(closeErr)
	}
	copied := make(chan error, 2)
	copyOutput := func(output io.Writer, reader io.Reader) {
		_, err := io.Copy(output, reader)
		if err != nil {
			cancel(err)
		}
		copied <- err
	}
	go copyOutput(stdout, stdoutReader)
	go copyOutput(stderr, stderrReader)
	firstCopyErr, secondCopyErr := <-copied, <-copied
	return errors.Join(command.Wait(), firstCopyErr, secondCopyErr, closeErr)
}

func closeOutputPipes(files ...*os.File) error {
	var result error
	for _, file := range files {
		if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			result = errors.Join(result, err)
		}
	}
	return result
}

type forwardingWriter struct {
	output io.Writer
	failed func(error)
}

func (w forwardingWriter) Write(data []byte) (int, error) {
	written, err := w.output.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.failed(err)
	}
	return written, err
}

func lookupEnvironment(environment []string, name string) (string, bool) {
	prefix := name + "="
	for index := len(environment) - 1; index >= 0; index-- {
		if strings.HasPrefix(environment[index], prefix) {
			return strings.TrimPrefix(environment[index], prefix), true
		}
	}
	return "", false
}

func joinedWriter(writers []io.Writer) io.Writer {
	switch len(writers) {
	case 0:
		return io.Discard
	case 1:
		return writers[0]
	default:
		return io.MultiWriter(writers...)
	}
}

func commandRecord(spec Spec) commandlog.Command {
	return commandlog.Command{
		Operation: spec.Operation, Executable: spec.Executable,
		Arguments: spec.Arguments, Directory: spec.Directory, Environment: spec.Environment,
	}
}
