// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestVolumeListIncludesAbsoluteBackingPath(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	path := filepath.Join(c.Store.Dir(), "volumes", "01990000-0000-7000-8000-000000000001", "disk.raw")
	if !filepath.IsAbs(path) {
		t.Fatalf("test volume path %q is not absolute", path)
	}
	if err := c.Store.AddVolume(t.Context(), domain.Volume{
		ID:        "01990000-0000-7000-8000-000000000001",
		Name:      "demo/data",
		Path:      path,
		SizeBytes: 40 << 30,
		Phase:     domain.VolumeReady,
		Stack:     "demo",
		CreatedAt: time.Unix(1, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"volume", "ls"}); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	output := stdout.String()
	if !strings.Contains(output, "TYPE") || !strings.Contains(output, "data") || !strings.Contains(output, "PATH") || !strings.Contains(output, path) {
		t.Fatalf("volume ls output = %q, want data TYPE and PATH column containing %q", output, path)
	}
}
