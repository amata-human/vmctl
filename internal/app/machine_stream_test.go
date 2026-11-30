// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type testConsoleConnection struct {
	io.Reader
	io.Writer
}

func (testConsoleConnection) Close() error { return nil }

func TestMachineLogsReturnsResolvedConsoleStream(t *testing.T) {
	console := io.NopCloser(strings.NewReader("booted\n"))
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			return domain.Machine{ID: "machine-id", Name: target}, nil
		},
		OpenConsole: func(machine domain.Machine) (io.ReadCloser, error) {
			if machine.ID != "machine-id" {
				t.Fatalf("console machine = %#v", machine)
			}
			return console, nil
		},
	})
	response, err := service.Logs(t.Context(), MachineTargetRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.Name != "node" || response.Console != console {
		t.Fatalf("response = %#v", response)
	}
}

func TestMachineConsoleReturnsResolvedInteractiveConnection(t *testing.T) {
	connection := testConsoleConnection{Reader: strings.NewReader("login: "), Writer: io.Discard}
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			actions = append(actions, "resolve "+target)
			return domain.Machine{ID: "machine-id", Name: target, State: domain.MachineRunning}, nil
		},
		ConnectConsole: func(_ context.Context, machine domain.Machine) (io.ReadWriteCloser, error) {
			actions = append(actions, "connect "+machine.Name)
			return connection, nil
		},
	})
	response, err := service.Console(t.Context(), MachineTargetRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.Name != "node" || response.Connection != connection {
		t.Fatalf("response = %#v", response)
	}
	if !reflect.DeepEqual(actions, []string{"resolve node", "connect node"}) {
		t.Fatalf("actions = %#v", actions)
	}
}

func TestMachineConsoleRejectsStoppedMachineBeforeConnecting(t *testing.T) {
	connected := false
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(context.Context, string) (domain.Machine, error) {
			return domain.Machine{Name: "node", State: domain.MachineStopped}, nil
		},
		ConnectConsole: func(context.Context, domain.Machine) (io.ReadWriteCloser, error) {
			connected = true
			return nil, nil
		},
	})
	_, err := service.Console(t.Context(), MachineTargetRequest{Target: "node"})
	if err == nil || err.Error() != "machine interactive console is unavailable\n  machine: node\n  current state: stopped\n  required state: running\n  hint: run 'vm start node' first" {
		t.Fatalf("Console() error = %v", err)
	}
	if connected {
		t.Fatal("Console() connected to a stopped machine")
	}
}

func TestMachineShellReturnsPreparedTypedSession(t *testing.T) {
	var actions []string
	var receivedCommand []string
	service := NewMachineService(MachineServiceConfig{

		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			actions = append(actions, "resolve "+target)
			return domain.Machine{ID: "machine-id", Name: target, State: domain.MachineRunning}, nil
		},
		PrepareShell: func(_ context.Context, machine domain.Machine, command []string) (MachineShellSession, error) {
			actions = append(actions, "prepare "+machine.Name)
			receivedCommand = append([]string(nil), command...)
			return func(_ context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
				actions = append(actions, "open")
				if stdin == nil || stdout == nil || stderr == nil {
					t.Fatal("session streams are nil")
				}
				return nil
			}, nil
		},
	})
	response, err := service.Shell(t.Context(), MachineShellRequest{Target: "node", RemoteCommand: []string{"uname", "-a"}})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := response.Session(t.Context(), strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(receivedCommand, []string{"uname", "-a"}) {
		t.Fatalf("remote command = %#v", receivedCommand)
	}
	if !reflect.DeepEqual(actions, []string{"resolve node", "prepare node", "open"}) {
		t.Fatalf("actions = %#v", actions)
	}
}

func TestMachineShellPreparesItsResolvedTarget(t *testing.T) {
	machine := domain.Machine{ID: "bmc-id", Name: "bmc", State: domain.MachineRunning}

	service := NewMachineService(MachineServiceConfig{

		ResolveMachine: func(context.Context, string) (domain.Machine, error) { return machine, nil },

		PrepareShell: func(context.Context, domain.Machine, []string) (MachineShellSession, error) {
			return func(context.Context, io.Reader, io.Writer, io.Writer) error { return nil }, nil
		},
	})
	if _, err := service.Shell(t.Context(), MachineShellRequest{Target: "bmc"}); err != nil {
		t.Fatal(err)
	}

}

func TestMachineShellRejectsStoppedMachineBeforePreparation(t *testing.T) {
	prepared := false
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(context.Context, string) (domain.Machine, error) {
			return domain.Machine{Name: "node", State: domain.MachineStopped}, nil
		},
		PrepareShell: func(context.Context, domain.Machine, []string) (MachineShellSession, error) {
			prepared = true
			return nil, nil
		},
	})
	_, err := service.Shell(t.Context(), MachineShellRequest{Target: "node"})
	if err == nil || err.Error() != "machine shell is unavailable\n  machine: node\n  current state: stopped\n  required state: running\n  hint: run 'vm start node' first" {
		t.Fatalf("Shell() error = %v", err)
	}
	if prepared {
		t.Fatal("Shell() prepared a stopped machine session")
	}
}
