// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
)

func TestStackV1RuntimeOperationsRejectBeforeDependencies(t *testing.T) {
	// No runtime dependencies are configured: reaching any of them is a bug.
	service := stackApplication{}
	config := vmstack.Config{Version: vmstack.FormatVersionV1, Name: "_lab", Source: "/lab/vm.yaml"}
	tests := []struct {
		name string
		run  func() error
	}{
		{"build", func() error { _, err := service.build(t.Context(), StackBuildRequest{Config: config}); return err }},
		{"push", func() error { _, err := service.push(t.Context(), StackPushRequest{Config: config}); return err }},
		{"pull", func() error { _, err := service.pull(t.Context(), StackPullRequest{Config: config}); return err }},
		{"up", func() error { _, err := service.prepareUp(t.Context(), StackUpRequest{Config: config}); return err }},
		{"up", func() error {
			_, err := service.up(t.Context(), ApplyStackUpRequest{Plan: StackUpPlan{config: config}})
			return err
		}},
		{"ps", func() error { _, err := service.list(t.Context(), StackListRequest{Config: config}); return err }},
		{"stop", func() error { _, err := service.stop(t.Context(), config, nil); return err }},
		{"down", func() error { _, err := service.down(t.Context(), config, vmstack.DownOptions{}); return err }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.run()
			var detail *diagnostic.Error
			if !errors.As(err, &detail) || detail.Code != diagnostic.CodeUnavailable {
				t.Fatalf("error = %v; want unavailable diagnostic", err)
			}
			want := "stack format 1.0 runtime operations are not implemented\n" +
				"  stack: _lab\n  source: /lab/vm.yaml\n  command: vm stack " + test.name +
				"\n  hint: use 'vm stack validate' or 'vm stack config' to check this stack"
			if err.Error() != want {
				t.Fatalf("diagnostic = %q; want %q", err, want)
			}
		})
	}
}
