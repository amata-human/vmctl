// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type interactiveConsoleConnectorFunc func(context.Context, domain.Machine) (io.ReadWriteCloser, error)

func (fn interactiveConsoleConnectorFunc) ConnectConsole(ctx context.Context, machine domain.Machine) (io.ReadWriteCloser, error) {
	return fn(ctx, machine)
}

func TestCopyConsoleInputUsesLineStartEscapes(t *testing.T) {
	var guest, notices bytes.Buffer
	err := copyConsoleInput(strings.NewReader("login\r~?~~root\rnot~.escape\r~x\r~."), &guest, &notices)
	if !errors.Is(err, errConsoleDetach) {
		t.Fatalf("copyConsoleInput() error = %v", err)
	}
	if got, want := guest.String(), "login\r~root\rnot~.escape\r~x\r"; got != want {
		t.Fatalf("guest input = %q, want %q", got, want)
	}
	if notices.String() != consoleEscapeHelp {
		t.Fatalf("escape help = %q, want %q", notices.String(), consoleEscapeHelp)
	}
}

func TestCopyConsoleInputFlushesPendingEscapeAtEOF(t *testing.T) {
	var guest bytes.Buffer
	err := copyConsoleInput(strings.NewReader("command\r~"), &guest, io.Discard)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("copyConsoleInput() error = %v", err)
	}
	if got, want := guest.String(), "command\r~"; got != want {
		t.Fatalf("guest input = %q, want %q", got, want)
	}
}

func TestRunConsoleSessionCancellationUnblocksTerminalInput(t *testing.T) {
	input, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = inputWriter.Close() })
	connection, guest := net.Pipe()
	t.Cleanup(func() { _ = guest.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		result <- runConsoleSession(ctx, connection, input, io.Discard, io.Discard)
	}()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runConsoleSession() error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("runConsoleSession() did not unblock terminal input after cancellation")
	}
}

func TestConsolePollFDRejectsDescriptorOutsidePollRange(t *testing.T) {
	fd := uintptr(math.MaxInt32) + 1
	_, err := consolePollFD(fd)
	want := "console terminal file descriptor 2147483648 exceeds poll limit 2147483647"
	if err == nil || err.Error() != want {
		t.Fatalf("consolePollFD(%d) error = %q, want %q", fd, err, want)
	}
}

func TestMachineConsoleAttachesAndDetachesWithSSHStyleEscape(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	c.Stdin = strings.NewReader("root\r~.")
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	client, guest := net.Pipe()
	t.Cleanup(func() { _ = guest.Close() })
	c.InteractiveConsole = interactiveConsoleConnectorFunc(func(_ context.Context, machine domain.Machine) (io.ReadWriteCloser, error) {
		if machine.Name != "node" {
			t.Fatalf("console machine = %q", machine.Name)
		}
		return client, nil
	})
	guestInput := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(guest)
		guestInput <- string(data)
	}()

	if code := c.Run(t.Context(), []string{"machine", "console", "node"}); code != 0 {
		t.Fatalf("console code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := <-guestInput, "root\r"; got != want {
		t.Fatalf("guest input = %q, want %q", got, want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("console stdout = %q", stdout.String())
	}
	wantStderr := "Connected to node. Escape character is '~'.\n\r\nConnection to node closed.\r\n"
	if stderr.String() != wantStderr {
		t.Fatalf("console stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunConsoleModesThroughDaemon(t *testing.T) {
	machine := domain.Machine{ID: "machine-id", Name: "generated-name"}
	started := app.MachineResponse{Machine: machine}
	for _, tc := range []struct {
		name      string
		options   []string
		grouped   bool
		attach    bool
		conflict  bool
		openError bool
	}{
		{name: "default detached"},
		{name: "explicit detached", options: []string{"--detach"}},
		{name: "short detached", options: []string{"-d"}},
		{name: "attached", options: []string{"--attach"}, attach: true},
		{name: "grouped attached", options: []string{"--attach"}, grouped: true, attach: true},
		{name: "conflicting modes", options: []string{"--attach", "-d"}, conflict: true},
		{name: "console unavailable after startup", options: []string{"--attach"}, attach: true, openError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs, connections int
			guestDone := make(chan error, 1)
			service := app.MachineService{
				Run: func(_ context.Context, request app.RunMachineRequest) (app.MachineResponse, error) {
					runs++
					if request.Image != "demo/base" {
						t.Fatalf("run image = %q", request.Image)
					}
					return started, nil
				},
				Console: func(_ context.Context, request app.MachineTargetRequest) (app.MachineConsoleResponse, error) {
					connections++
					if runs != 1 || request.Target != machine.ID {
						t.Fatalf("console target = %q after %d runs", request.Target, runs)
					}
					if tc.openError {
						return app.MachineConsoleResponse{}, errors.New("console disconnected")
					}
					client, guest := net.Pipe()
					go func() {
						_, err := io.WriteString(guest, "guest login: ")
						if err == nil {
							var input []byte
							input, err = io.ReadAll(guest)
							if err == nil && string(input) != "root\r" {
								err = fmt.Errorf("guest input = %q, want root and carriage return", input)
							}
						}
						guestDone <- errors.Join(err, guest.Close())
					}()
					return app.MachineConsoleResponse{Machine: machine, Connection: client}, nil
				},
			}
			factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Machines: service, Close: func() error { return nil }}, nil
			}
			var stdout, stderr bytes.Buffer
			client := New(&stdout, &stderr)
			client.executionMode = executionClient
			client.daemonDispatch = func(_ context.Context, arguments []string, stateDir string, cfg vmdconfig.VMDConfig) (int, error) {
				// The daemon starts a new request context across the Unix socket.
				return RunDaemonCommand(t.Context(), factory, vmd.CommandInvocation{
					Arguments: arguments, Directory: stateDir, StateDir: stateDir, Configuration: cfg,
					Stdin: strings.NewReader("root\r~."), Stdout: &stdout, Stderr: &stderr,
				})
			}
			args := []string{"--state-dir", t.TempDir()}
			if tc.grouped {
				args = append(args, "machine")
			}
			args = append(args, "run")
			args = append(args, tc.options...)
			code := client.Run(t.Context(), append(args, "demo/base"))
			switch {
			case tc.conflict:
				want := "vm: machine run modes are incompatible\n  command: vm run\n  options: --attach, --detach\n  hint: choose either '--attach' or '--detach'\n"
				if code != 2 || runs != 0 || connections != 0 || stdout.Len() != 0 || stderr.String() != want {
					t.Fatalf("conflicting run = %d, runs=%d consoles=%d stdout=%q stderr=%q", code, runs, connections, stdout.String(), stderr.String())
				}
			case tc.openError:
				want := "vm: machine started but its console session failed\n  machine: generated-name\n  machine ID: machine-id\n  reason:\n    console disconnected\n  hint: reconnect with 'vm machine console machine-id'\n"
				if code != 1 || runs != 1 || connections != 1 || stdout.Len() != 0 || stderr.String() != want {
					t.Fatalf("console failure = %d, runs=%d consoles=%d stdout=%q stderr=%q", code, runs, connections, stdout.String(), stderr.String())
				}
			case tc.attach:
				if code != 0 || runs != 1 || connections != 1 || stdout.String() != "guest login: " {
					t.Fatalf("attached run = %d, runs=%d consoles=%d stdout=%q stderr=%q", code, runs, connections, stdout.String(), stderr.String())
				}
				if err := <-guestDone; err != nil {
					t.Fatal(err)
				}
			default:
				if code != 0 || runs != 1 || connections != 0 || stdout.String() != machine.ID+"\n" || stderr.Len() != 0 {
					t.Fatalf("detached run = %d, runs=%d consoles=%d stdout=%q stderr=%q", code, runs, connections, stdout.String(), stderr.String())
				}
			}
		})
	}
}

func TestMachineConsoleRequiresExactlyOneMachine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())

	if code := c.Run(t.Context(), []string{"machine", "console"}); code != 2 {
		t.Fatalf("console code = %d, want 2", code)
	}
	want := "vm: machine is required\n" +
		"  command: vm machine console\n" +
		"  usage: vm machine console <machine>\n"
	if stderr.String() != want || stdout.Len() != 0 {
		t.Fatalf("console stdout = %q, stderr = %q, want stderr %q", stdout.String(), stderr.String(), want)
	}
}

func TestMachineConsoleCompletionOffersMachineNames(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"__complete", "machine", "console", "no"}); code != 0 {
		t.Fatalf("completion code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := stdout.String(), "node\n"; got != want {
		t.Fatalf("completion = %q, want %q", got, want)
	}
}
