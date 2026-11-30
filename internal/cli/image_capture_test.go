// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
	"testing"
)

func TestImageCaptureCLI(t *testing.T) {
	stateDir := t.TempDir()
	var got app.CaptureImageRequest
	factory := app.RuntimeFactory(func(context.Context, app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: stateDir, Images: app.ImageService{Capture: func(_ context.Context, r app.CaptureImageRequest) (app.ImageResponse, error) {
			got = r
			return app.ImageResponse{Image: domain.Image{Hash: "sha256:captured"}}, nil
		}}, Close: func() error { return nil }}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	if code := command.Run(t.Context(), []string{"--state-dir", stateDir, "image", "capture", "-t", "saved", "node"}); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, &stderr)
	}
	if got.Target != "node" || got.Tag != "saved" || stdout.String() != "sha256:captured\n" {
		t.Fatalf("request=%#v output=%s", got, &stdout)
	}
}
