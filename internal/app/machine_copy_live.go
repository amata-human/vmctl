// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"os"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinecopy"
	"github.com/NVIDIA/vmctl/internal/state"
)

func newLiveCopyFactory() CopyFactory {
	return func(store *state.Store, scope Scope) CopyResolvedMachineFiles {
		return func(ctx context.Context, machine domain.Machine, request machinecopy.Request) error {
			sshIdentity, err := store.GuestSSHIdentity(ctx, machine)
			if err != nil {
				return err
			}
			executable, err := os.Executable()
			if err != nil {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable path could not be determined", Hint: "retry using the repository-built vm executable", Cause: err}
			}
			client := machinecopy.Client{
				VMExecutable: executable, Identity: sshIdentity, SCP: toolscp.NewLive(scope.Stdout, scope.Stderr),
			}
			return client.Copy(ctx, machine, request)
		}
	}
}
