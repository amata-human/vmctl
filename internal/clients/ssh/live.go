// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ssh

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/processgroup"
)

const maximumCapturedOutput = 4096

type processSpec struct {
	executable     string
	arguments      []string
	stdin          io.Reader
	stdout, stderr io.Writer
	directory      string
	environment    []string
}

type processResult struct {
	exited   bool
	exitCode int
}

type processRunner interface {
	Run(context.Context, processSpec) (processResult, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, spec processSpec) (processResult, error) {
	command := exec.CommandContext(ctx, spec.executable, spec.arguments...) // #nosec G204 -- the client constructs a fixed ssh executable and argv without a shell
	processgroup.ConfigureCancellation(command)
	command.Stdin, command.Stdout, command.Stderr = spec.stdin, spec.stdout, spec.stderr
	command.Dir = spec.directory
	command.Env = spec.environment
	err := command.Run()
	if err == nil {
		return processResult{exited: true, exitCode: 0}, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return processResult{exited: true, exitCode: exit.ExitCode()}, err
	}
	return processResult{}, err
}

type Live struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	runner         processRunner
}

var _ Client = (*Live)(nil)

func NewLive(stdin io.Reader, stdout, stderr io.Writer) *Live {
	return &Live{stdin: stdin, stdout: stdout, stderr: stderr, runner: execRunner{}}
}

func (c *Live) Open(ctx context.Context, request SessionRequest) error {
	directory, _ := invocation.Directory(ctx)
	environment, scoped := invocation.Environ(ctx)
	if !scoped {
		environment = nil
	}
	result, err := action.DoValue(ctx, "open guest SSH session", func() (processResult, error) {
		return c.processRunner().Run(ctx, processSpec{
			executable: "ssh", arguments: buildArguments(request, false, len(request.Command) == 0),
			stdin: c.stdin, stdout: c.stdout, stderr: c.stderr, directory: directory, environment: environment,
		})
	})
	if err == nil {
		return nil
	}
	if result.exited {
		return &ExitError{Code: result.exitCode, Cause: err}
	}
	return startError(err)
}

func (c *Live) Run(ctx context.Context, request SessionRequest) (Result, error) {
	directory, _ := invocation.Directory(ctx)
	environment, scoped := invocation.Environ(ctx)
	if !scoped {
		environment = nil
	}
	var stdout, stderr cappedBuffer
	process, err := action.DoValue(ctx, "run guest SSH command", func() (processResult, error) {
		return c.processRunner().Run(ctx, processSpec{
			executable: "ssh", arguments: buildArguments(request, true, false),
			stdout: &stdout, stderr: &stderr, directory: directory, environment: environment,
		})
	})
	result := Result{ExitCode: process.exitCode, Stdout: stdout.String(), Stderr: stderr.String()}
	if err == nil || process.exited {
		return result, nil
	}
	return Result{}, startError(err)
}

func (c *Live) processRunner() processRunner {
	if c.runner == nil {
		c.runner = execRunner{}
	}
	return c.runner
}

func startError(cause error) error {
	return &StartError{
		Executable: "ssh",
		Missing:    errors.Is(cause, exec.ErrNotFound) || errors.Is(cause, os.ErrNotExist),
		Cause:      cause,
	}
}

func buildArguments(request SessionRequest, batch, tty bool) []string {
	proxy := shellQuote(request.VMExecutable) + " _vsock-connect " + strconv.FormatUint(uint64(request.VsockCID), 10) + " 22"
	arguments := []string{
		"-i", request.IdentityPath,
		"-o", "IdentitiesOnly=yes",
	}
	arguments = append(arguments, hostKeyOptions(request.KnownHostsPath)...)
	arguments = append(arguments, "-o", "LogLevel=ERROR")
	if batch {
		arguments = append(arguments, "-o", "BatchMode=yes")
	}
	arguments = append(arguments, "-o", "ProxyCommand="+proxy)
	if tty {
		arguments = append(arguments, "-t")
	}
	arguments = append(arguments, request.User+"@vm-"+request.MachineID)
	if len(request.Command) != 0 {
		quoted := make([]string, 0, len(request.Command))
		for _, argument := range request.Command {
			quoted = append(quoted, shellQuote(argument))
		}
		arguments = append(arguments, strings.Join(quoted, " "))
	}
	return arguments
}

// hostKeyOptions verifies guest host keys only against knownHostsPath when it
// is set; otherwise guest host keys are neither verified nor recorded.
func hostKeyOptions(knownHostsPath string) []string {
	if knownHostsPath == "" {
		return []string{"-o", "UserKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=no"}
	}
	return []string{
		"-o", "UserKnownHostsFile=" + knownHostsPath,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "StrictHostKeyChecking=yes",
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(value []byte) (int, error) {
	original := len(value)
	remaining := maximumCapturedOutput - b.Len()
	if remaining > 0 {
		if len(value) > remaining {
			value = value[:remaining]
		}
		if _, err := b.Buffer.Write(value); err != nil {
			return 0, err
		}
	}
	return original, nil
}
