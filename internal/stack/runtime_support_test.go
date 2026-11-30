// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestV1StackServicesRejectBeforeAccessingState(t *testing.T) {
	service := StackService{}
	config := Config{Version: FormatVersionV1, Name: "_lab"}
	tests := []struct {
		name string
		run  func() error
	}{
		{"resolve", func() error { _, err := service.ResolveUp(t.Context(), config); return err }},
		{"up", func() error { _, err := service.Up(t.Context(), config, UpTargets{}, UpRequest{}); return err }},
		{"up request", func() error {
			_, err := service.Up(t.Context(), Config{}, UpTargets{}, UpRequest{Config: config})
			return err
		}},
		{"stop", func() error { _, err := service.Stop(t.Context(), config, nil); return err }},
		{"down", func() error { _, err := service.Down(t.Context(), config, DownOptions{}); return err }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.run()
			var detail *diagnostic.Error
			if !errors.As(err, &detail) || detail.Code != diagnostic.CodeUnavailable {
				t.Fatalf("error = %v; want unavailable diagnostic before state access", err)
			}
		})
	}
	for _, version := range []string{"", FormatVersion, FormatVersionV2, FormatVersionV3, FormatVersionV4, FormatVersionV5, FormatVersionV6, FormatVersionV7} {
		if err := (Config{Version: version}).RequireRuntimeSupport("up"); err != nil {
			t.Fatalf("legacy version %q rejected: %v", version, err)
		}
	}
}
