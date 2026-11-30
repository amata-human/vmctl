// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package machinecopy adapts managed machine identity to the host SCP client.
package machinecopy

import (
	"context"
	"errors"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

type Request struct {
	LocalPath string
	GuestPath string
	Direction toolscp.Direction
}

type Client struct {
	VMExecutable string
	Identity     identity.Identity
	SCP          toolscp.Client
}

func (c Client) Copy(ctx context.Context, machine domain.Machine, request Request) error {
	if machine.VsockCID < 3 {
		return &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "machine does not expose a file-copy connection",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "missing field", Value: "vsock CID"}},
			Hint:   "recreate the machine with a valid runtime configuration",
		}
	}
	user := machine.SSHUser
	if user == "" {
		user = "vm"
	}
	client := c.SCP
	if client == nil {
		client = toolscp.NewLive(nil, nil)
	}
	err := client.Copy(ctx, toolscp.Request{
		VMExecutable: c.VMExecutable, IdentityPath: c.Identity.PrivateKeyPath, KnownHostsPath: c.Identity.KnownHostsPath,
		MachineID: machine.ID, VsockCID: machine.VsockCID, User: user,
		LocalPath: request.LocalPath, GuestPath: request.GuestPath, Direction: request.Direction,
	})
	if err == nil {
		return nil
	}
	if errors.Is(err, toolscp.ErrNotInstalled) {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "SCP client is not installed",
			Fields: []diagnostic.Field{{Label: "required executable", Value: "scp"}},
			Hint:   "install an OpenSSH client and retry", Cause: err,
		}
	}
	var exit *toolscp.ExitError
	if errors.As(err, &exit) {
		return err
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "SCP client could not be started",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "executable", Value: "scp"}}, Cause: err,
	}
}
