// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"fmt"
	"io"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type OpenMachineLogs func(context.Context, MachineTargetRequest) (MachineLogsResponse, error)
type OpenMachineConsole func(context.Context, MachineTargetRequest) (MachineConsoleResponse, error)
type OpenMachineShell func(context.Context, MachineShellRequest) (MachineShellResponse, error)

type OpenResolvedMachineConsole func(domain.Machine) (io.ReadCloser, error)
type ConnectResolvedMachineConsole func(context.Context, domain.Machine) (io.ReadWriteCloser, error)
type PrepareResolvedMachineShell func(context.Context, domain.Machine, []string) (MachineShellSession, error)

type MachineShellSession func(context.Context, io.Reader, io.Writer, io.Writer) error

type MachineLogsResponse struct {
	Machine domain.Machine
	Console io.ReadCloser
}

type MachineConsoleResponse struct {
	Machine    domain.Machine
	Connection io.ReadWriteCloser
}

type MachineShellRequest struct {
	Target        string
	RemoteCommand []string
}

type MachineShellResponse struct {
	Machine domain.Machine
	Session MachineShellSession
}

func (s machineApplication) logs(ctx context.Context, request MachineTargetRequest) (MachineLogsResponse, error) {
	if s.config.ResolveMachine == nil {
		return MachineLogsResponse{}, unavailableMachineOperation("logs")
	}
	machine, err := s.config.ResolveMachine(ctx, request.Target)
	if err != nil {
		return MachineLogsResponse{}, err
	}
	if s.config.OpenConsole == nil {
		return MachineLogsResponse{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine serial console is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "use a QEMU backend that records the machine serial console",
		}
	}
	console, err := s.config.OpenConsole(machine)
	if err != nil {
		return MachineLogsResponse{}, err
	}
	return MachineLogsResponse{Machine: machine, Console: console}, nil
}

func (s machineApplication) console(ctx context.Context, request MachineTargetRequest) (MachineConsoleResponse, error) {
	if s.config.ResolveMachine == nil || s.config.ConnectConsole == nil {
		return MachineConsoleResponse{}, unavailableMachineOperation("interactive console")
	}
	machine, err := s.config.ResolveMachine(ctx, request.Target)
	if err != nil {
		return MachineConsoleResponse{}, err
	}
	if machine.State != domain.MachineRunning {
		return MachineConsoleResponse{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine interactive console is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}, {Label: "required state", Value: "running"}},
			Hint:   fmt.Sprintf("run 'vm start %s' first", machine.Name),
		}
	}
	connection, err := s.config.ConnectConsole(ctx, machine)
	if err != nil {
		return MachineConsoleResponse{}, err
	}
	return MachineConsoleResponse{Machine: machine, Connection: connection}, nil
}

func (s machineApplication) shell(ctx context.Context, request MachineShellRequest) (MachineShellResponse, error) {
	if s.config.ResolveMachine == nil || s.config.PrepareShell == nil {
		return MachineShellResponse{}, unavailableMachineOperation("shell")
	}
	machine, err := s.config.ResolveMachine(ctx, request.Target)
	if err != nil {
		return MachineShellResponse{}, err
	}
	if machine.State != domain.MachineRunning {
		return MachineShellResponse{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine shell is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}, {Label: "required state", Value: "running"}},
			Hint:   fmt.Sprintf("run 'vm start %s' first", machine.Name),
		}
	}
	session, err := s.config.PrepareShell(ctx, machine, append([]string(nil), request.RemoteCommand...))
	if err != nil {
		return MachineShellResponse{}, err
	}
	if session == nil {
		return MachineShellResponse{}, unavailableMachineOperation("shell session")
	}
	return MachineShellResponse{Machine: machine, Session: session}, nil
}
