// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package shell

import (
	"context"
	"errors"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

type Client struct {
	VMExecutable string
	Identity     identity.Identity
	SSH          toolssh.Client
}

func (c Client) Open(ctx context.Context, machine domain.Machine, remoteCommand []string) error {
	if machine.VsockCID < 3 {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "machine does not expose a shell connection", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "missing field", Value: "vsock CID"}}, Hint: "recreate the machine with a valid runtime configuration"}
	}
	user := machine.SSHUser
	if user == "" {
		user = "vm"
	}
	client := c.SSH
	if client == nil {
		client = toolssh.NewLive(nil, nil, nil)
	}
	err := client.Open(ctx, toolssh.SessionRequest{
		VMExecutable: c.VMExecutable, IdentityPath: c.Identity.PrivateKeyPath, KnownHostsPath: c.Identity.KnownHostsPath,
		MachineID: machine.ID, VsockCID: machine.VsockCID, User: user,
		Command: remoteCommand,
	})
	if err == nil {
		return nil
	}
	if errors.Is(err, toolssh.ErrNotInstalled) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "SSH client is not installed", Fields: []diagnostic.Field{{Label: "required executable", Value: "ssh"}}, Hint: "install an OpenSSH client and retry", Cause: err}
	}
	var exit *toolssh.ExitError
	if errors.As(err, &exit) {
		return err
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "SSH client could not be started", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "executable", Value: "ssh"}}, Cause: err}
}
