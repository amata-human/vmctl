// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/cli"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func main() {
	ctx, stop := signal.NotifyContext(context.TODO(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	config := vmdconfig.Default()
	if err := logging.Configure(os.Stderr, config.LogLevel); err != nil {
		if writeErr := writeMainDiagnostic(os.Stderr, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon logging configuration is invalid", Cause: err}); writeErr != nil {
			stop()
			os.Exit(1)
		}
		stop()
		os.Exit(2)
	}

	profiler, err := startProfilerFromEnvironment(os.Args[1:], os.Stderr)
	if err != nil {
		if writeErr := writeMainDiagnostic(os.Stderr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "pprof server could not be started", Fields: []diagnostic.Field{{Label: "stage", Value: "open loopback listener"}}, Hint: "unset VM_PPROF_ADDR or choose an available loopback address", Cause: err}); writeErr != nil {
			stop()
			os.Exit(1)
		}
		stop()
		os.Exit(2)
	}

	var runtimeFactory app.RuntimeFactory
	runner := func(runCtx context.Context, request vmd.CommandInvocation) (int, error) {
		return cli.RunDaemonCommand(runCtx, runtimeFactory, request)
	}
	runtimeFactory = app.NewLiveRuntimeFactoryWithCommandRunner(runner, config)
	code := cli.ExitCodeWithRuntimeFactoryAndConfig(ctx, runtimeFactory, config)
	if profiler != nil {
		if _, err := fmt.Fprintf(os.Stderr, "vm: command completed with exit status %d; blocking to allow pprof connection; send SIGINT or SIGTERM to exit\n", code); err != nil {
			code = 1
		} else {
			select {
			case <-ctx.Done():
			case serveErr := <-profiler.Failures():
				if writeErr := writeMainDiagnostic(os.Stderr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "pprof server failed", Fields: []diagnostic.Field{{Label: "stage", Value: "serve profiling requests"}}, Hint: "inspect the loopback listener and retry", Cause: serveErr}); writeErr != nil {
					code = 1
				}
				code = 1
			}
		}
		if closeErr := profiler.Close(); closeErr != nil {
			if writeErr := writeMainDiagnostic(os.Stderr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "pprof server could not be closed", Fields: []diagnostic.Field{{Label: "stage", Value: "close profiling listener"}}, Cause: closeErr}); writeErr != nil {
				code = 1
			}
			code = 1
		}
	}
	stop()
	os.Exit(code)
}

func writeMainDiagnostic(output io.Writer, err error) error {
	_, writeErr := fmt.Fprintf(output, "vm: %s\n", err.Error())
	return writeErr
}
