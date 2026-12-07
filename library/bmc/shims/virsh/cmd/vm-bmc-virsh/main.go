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
	"time"

	"github.com/NVIDIA/vmctl/internal/vsock"
	virsh "github.com/NVIDIA/vmctl/library/bmc/shims/virsh/internal"
	"golang.org/x/term"
)

// watchCommand is the internal entry point of the detached escalation watcher.
// bmc-mock never sends it; the shim re-executes itself with it.
const watchCommand = "__watch-graceful-restart"

// containerLog is the BMC container's main process output, so watcher lines
// appear in the container log. The watcher discards output when it is unavailable.
const containerLog = "/proc/1/fd/2"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(arguments []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fail := func(err error) int {
		if _, writeErr := fmt.Fprintf(stderr, "vm-bmc-virsh: %s\n", err); writeErr != nil {
			return 1
		}
		return 1
	}
	client := virsh.Client{Dialer: vsock.Dialer{}}
	if file, ok := stdout.(*os.File); ok {
		client.ShowAcknowledgment = term.IsTerminal(int(file.Fd()))
	}
	if len(arguments) == 3 && arguments[0] == watchCommand {
		return watch(ctx, client, arguments[1], arguments[2])
	}
	after, err := virsh.ParseGracefulRestartForceAfter(os.Getenv(virsh.GracefulRestartForceAfterEnv))
	if err != nil {
		return fail(err)
	}
	client.GracefulRestartForceAfter = after
	client.StartEscalation = startWatcher
	output, err := client.Run(ctx, arguments)
	if err != nil {
		return fail(err)
	}
	if output == "" {
		return 0
	}
	if _, err := io.WriteString(stdout, output); err != nil {
		if _, writeErr := fmt.Fprintln(stderr, "vm-bmc-virsh: standard output cannot be written"); writeErr != nil {
			return 1
		}
		return 1
	}
	return 0
}

// startWatcher re-executes this shim in its own session with no inherited
// standard streams, so bmc-mock's virsh call returns immediately. It starts
// only this binary, never a third-party command, so it uses os.StartProcess
// rather than an internal/clients process adapter.
func startWatcher(operationID string, after time.Duration) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = null.Close() }()
	process, err := os.StartProcess(executable, []string{executable, watchCommand, operationID, after.String()}, &os.ProcAttr{
		Files: []*os.File{null, null, null},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		return err
	}
	return process.Release()
}

func watch(ctx context.Context, client virsh.Client, operationID, afterValue string) int {
	log := io.Discard
	if file, err := os.OpenFile(containerLog, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		defer func() { _ = file.Close() }()
		log = file
	}
	after, err := time.ParseDuration(afterValue)
	if err != nil {
		_, _ = fmt.Fprintf(log, "vm-bmc-virsh: graceful restart watcher: invalid delay %q\n", afterValue)
		return 2
	}
	release, claimed, err := virsh.ClaimGracefulRestartWatch(os.TempDir(), operationID)
	if err != nil {
		_, _ = fmt.Fprintf(log, "vm-bmc-virsh: graceful restart %s: watcher lock: %s\n", operationID, err)
		return 1
	}
	if !claimed {
		// A repeated GracefulRestart coalesced into this operation, which
		// another watcher already escalates.
		_, _ = fmt.Fprintf(log, "vm-bmc-virsh: graceful restart %s: already watched; not starting a second watcher\n", operationID)
		return 0
	}
	defer release()
	if err := client.WatchGracefulRestart(ctx, operationID, after, log); err != nil {
		return 1
	}
	return 0
}
