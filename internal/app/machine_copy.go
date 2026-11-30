// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"fmt"
	"strings"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinecopy"
)

type CopyMachineFiles func(context.Context, CopyMachineFilesRequest) error
type CopyResolvedMachineFiles func(context.Context, domain.Machine, machinecopy.Request) error

type CopyMachineFilesRequest struct {
	Target    string
	LocalPath string
	GuestPath string
	Direction toolscp.Direction
}

func (s machineApplication) copyFiles(ctx context.Context, request CopyMachineFilesRequest) error {
	if strings.TrimSpace(request.Target) == "" || strings.TrimSpace(request.LocalPath) == "" || strings.TrimSpace(request.GuestPath) == "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "machine copy request is incomplete"}
	}
	if request.Direction != toolscp.ToMachine && request.Direction != toolscp.FromMachine {
		return &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine copy direction is invalid",
			Fields: []diagnostic.Field{{Label: "received direction", Value: fmt.Sprint(request.Direction)}},
		}
	}
	if s.config.ResolveMachine == nil || s.config.CopyFilesResolved == nil {
		return unavailableMachineOperation("copy")
	}
	machine, err := s.config.ResolveMachine(ctx, request.Target)
	if err != nil {
		return err
	}
	if machine.State != domain.MachineRunning {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine file copy is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}, {Label: "required state", Value: "running"}},
			Hint:   fmt.Sprintf("run 'vm start %s' first", machine.Name),
		}
	}
	return s.config.CopyFilesResolved(ctx, machine, machinecopy.Request{
		LocalPath: request.LocalPath, GuestPath: request.GuestPath, Direction: request.Direction,
	})
}
