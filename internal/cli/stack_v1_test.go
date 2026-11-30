// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStackV1LocalCommandsAndRuntimeGate(t *testing.T) {
	path, err := filepath.Abs("testdata/stack-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"validate", "config", "build", "push", "pull", "up", "ps", "stop", "down"} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			// Intentionally omit the application: local commands and rejections
			// must never access a daemon, environment source, or runtime service.
			c := New(&stdout, &stderr)
			code := c.stack(t.Context(), []string{command}, stackOptions{file: path, checkTimeout: time.Second})
			if command == "validate" || command == "config" {
				if code != 0 || stderr.Len() != 0 {
					t.Fatalf("exit=%d stderr=%s", code, stderr.String())
				}
				if command == "config" {
					for _, retained := range []string{"machines:", "nics: {}", "value_from:", "VMCTL_TEST_UNSET_REGION", "${LITERAL}", "name: 42"} {
						if !strings.Contains(stdout.String(), retained) {
							t.Fatalf("normalized output lost %q: %s", retained, stdout.String())
						}
					}
				}
				return
			}
			want := "vm: stack format 1.0 runtime operations are not implemented\n  stack: _lab\n  source: " + path +
				"\n  command: vm stack " + command + "\n  hint: use 'vm stack validate' or 'vm stack config' to check this stack\n"
			if code == 0 || stderr.String() != want || stdout.Len() != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q; want %q", code, stdout.String(), stderr.String(), want)
			}
		})
	}
}
