// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmdconfig

import (
	"strings"
	"testing"
)

func TestQEMURuntimeConfigRejectsIncompleteSelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*VMDConfig)
		want      string
	}{
		{"relative path", func(c *VMDConfig) { c.QEMURuntimePath = "relative" }, "QEMU runtime directory must be absolute\n  runtime directory: relative"},
		{"missing build ID", func(c *VMDConfig) { c.QEMURuntimePath = "/opt/qemu" }, "preinstalled QEMU requires a build ID"},
		{"archive without checksum", func(c *VMDConfig) { c.QEMUPrebuiltURL = "https://mirror.example/runtime" }, "prebuilt QEMU requires both a URL and SHA-256 digest"},
		{"ambiguous source", func(c *VMDConfig) {
			c.QEMURuntimePath = "/opt/qemu"
			c.QEMURuntimeBuildID = strings.Repeat("a", 64)
			c.QEMUPrebuiltURL = "https://mirror.example/runtime"
			c.QEMUPrebuiltSHA256 = strings.Repeat("a", 64)
		}, "choose either a preinstalled QEMU directory or a prebuilt archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			tc.configure(&c)
			err := c.Validate()
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
