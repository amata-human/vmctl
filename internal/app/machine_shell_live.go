// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"io"
	"os"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/shell"
	"github.com/NVIDIA/vmctl/internal/state"
)

func newLiveShellFactory() ShellFactory {
	return func(store *state.Store) PrepareResolvedMachineShell {
		return func(ctx context.Context, machine domain.Machine, remoteCommand []string) (MachineShellSession, error) {
			sshIdentity, err := store.GuestSSHIdentity(ctx, machine)
			if err != nil {
				return nil, err
			}
			executable, err := os.Executable()
			if err != nil {
				return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable path could not be determined", Hint: "retry using the repository-built vm executable", Cause: err}
			}
			command := append([]string(nil), remoteCommand...)
			return func(sessionCtx context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
				client := shell.Client{
					VMExecutable: executable,
					Identity:     sshIdentity,
					SSH:          toolssh.NewLive(stdin, stdout, stderr),
				}
				return client.Open(sessionCtx, machine, command)
			}, nil
		}
	}
}
