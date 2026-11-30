// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package scp

import (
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

type processSpec struct {
	executable     string
	arguments      []string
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
	command := exec.CommandContext(ctx, spec.executable, spec.arguments...) // #nosec G204 -- the client constructs a fixed scp executable and argv without a shell
	processgroup.ConfigureCancellation(command)
	command.Stdout, command.Stderr = spec.stdout, spec.stderr
	command.Dir = spec.directory
	command.Env = spec.environment
	err := command.Run()
	if err == nil {
		return processResult{exited: true}, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return processResult{exited: true, exitCode: exit.ExitCode()}, err
	}
	return processResult{}, err
}

type Live struct {
	stdout, stderr io.Writer
	runner         processRunner
}

var _ Client = (*Live)(nil)

func NewLive(stdout, stderr io.Writer) *Live {
	return &Live{stdout: stdout, stderr: stderr, runner: execRunner{}}
}

func (c *Live) Copy(ctx context.Context, request Request) error {
	directory, _ := invocation.Directory(ctx)
	environment, scoped := invocation.Environ(ctx)
	if !scoped {
		environment = nil
	}
	result, err := action.DoValue(ctx, CopyAction, func() (processResult, error) {
		return c.processRunner().Run(ctx, processSpec{
			executable: "scp", arguments: buildArguments(request),
			stdout: c.stdout, stderr: c.stderr, directory: directory, environment: environment,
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

func (c *Live) processRunner() processRunner {
	if c.runner == nil {
		c.runner = execRunner{}
	}
	return c.runner
}

func startError(cause error) error {
	return &StartError{
		Executable: "scp",
		Missing:    errors.Is(cause, exec.ErrNotFound) || errors.Is(cause, os.ErrNotExist),
		Cause:      cause,
	}
}

func buildArguments(request Request) []string {
	proxy := shellQuote(request.VMExecutable) + " _vsock-connect " + strconv.FormatUint(uint64(request.VsockCID), 10) + " 22"
	arguments := []string{
		"-B",
		"-r",
		"-p",
		"-i", request.IdentityPath,
		"-o", "IdentitiesOnly=yes",
	}
	arguments = append(arguments, hostKeyOptions(request.KnownHostsPath)...)
	arguments = append(arguments, "-o", "LogLevel=ERROR", "-o", "ProxyCommand="+proxy)
	remote := request.User + "@vm-" + request.MachineID + ":" + rootedGuestPath(request.GuestPath)
	if request.Direction == FromMachine {
		return append(arguments, remote, request.LocalPath)
	}
	return append(arguments, request.LocalPath, remote)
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

func rootedGuestPath(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	return "/" + path
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
