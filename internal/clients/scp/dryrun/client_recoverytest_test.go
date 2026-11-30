// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package dryrun

import (
	"context"
	"testing"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
)

type dryRunRecoveryFixture struct {
	client  *Client
	request toolscp.Request
}

func TestCopyUsesTheLiveRecoveryBoundary(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*dryRunRecoveryFixture]{
		New: func(*testing.T) *dryRunRecoveryFixture {
			return &dryRunRecoveryFixture{
				client: New(),
				request: toolscp.Request{
					MachineID: "machine-id", LocalPath: "/source", GuestPath: "/destination", Direction: toolscp.ToMachine,
				},
			}
		},
		Run: func(ctx context.Context, fixture *dryRunRecoveryFixture) error {
			return fixture.client.Copy(ctx, fixture.request)
		},
		Verify: func(t *testing.T, fixture *dryRunRecoveryFixture) {
			requests := fixture.client.Requests()
			if len(requests) == 0 || requests[len(requests)-1] != fixture.request {
				t.Fatalf("SCP requests = %#v, want final request %#v", requests, fixture.request)
			}
		},
		CancelAtActions: true,
		WantPlan:        []string{toolscp.CopyAction},
	})
}
