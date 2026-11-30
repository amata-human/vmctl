// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
)

func TestCleanupCanReachInterruptedRestore(t *testing.T) {
	for _, force := range []bool{false, true} {
		for _, operation := range []string{"machine", "stack-file", "stack-name"} {
			t.Run(operation+map[bool]string{true: "-force", false: "-normal"}[force], func(t *testing.T) {

				called := false

				down := func(_ context.Context, _ vmstack.Config, options vmstack.DownOptions) (vmstack.Result, error) {
					called = true
					if options.Force != force {
						t.Fatal("lost force")
					}
					return vmstack.Result{}, nil
				}
				stack := stackApplication{config: StackServiceConfig{DownResolved: down, DownRegisteredResolved: func(ctx context.Context, _ string, options vmstack.DownOptions) (vmstack.Result, error) {
					return down(ctx, vmstack.Config{}, options)
				}}}
				machine := machineApplication{config: MachineServiceConfig{DestroyResolved: func(_ context.Context, request lifecycle.DestructionRequest) (domain.Machine, error) {
					called = true
					if request.Force != force {
						t.Fatal("lost force")
					}
					return domain.Machine{}, nil
				}}}
				var err error
				switch operation {
				case "machine":
					_, err = machine.destroy(t.Context(), DestroyMachinesRequest{Targets: []string{"partial"}, Force: force})
				case "stack-file":
					_, err = stack.down(t.Context(), vmstack.Config{}, vmstack.DownOptions{Force: force})
				case "stack-name":
					_, err = stack.downRegistered(t.Context(), StackTargetRequest{Name: "partial", Force: force})
				}
				if err != nil || !called {
					t.Fatalf("cleanup blocked: called=%t err=%v", called, err)
				}
			})
		}
	}
}
