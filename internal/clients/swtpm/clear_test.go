// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package swtpm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestClearOfflineRetainsBoundedEmulatorStderr(t *testing.T) {
	for _, large := range []bool{false, true} {
		name := "short"
		if large {
			name = "truncated"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "state")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			padding := ""
			if large {
				padding = strings.Repeat("x", 32<<10)
			}
			// A failed emulator can explain its failure before accepting any
			// TPM command. No real emulator or TPM tools are needed here.
			script := "#!/bin/sh\nprintf 'emulator-start: " + padding + " state lock denied\\n' >&2\nexit 42\n"
			if err := os.WriteFile(filepath.Join(root, "swtpm"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", root)
			err := ClearOffline(t.Context(), dir)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 42 {
				t.Fatalf("emulator exit cause lost: %v", err)
			}
			if !strings.Contains(err.Error(), "emulator-start:") || !strings.Contains(err.Error(), "state lock denied") {
				t.Fatalf("emulator explanation lost: %v", err)
			}
			if large && (!strings.Contains(err.Error(), "stderr truncated") || len(err.Error()) > 10<<10) {
				t.Fatalf("stderr was not explicitly bounded: diagnostic bytes=%d", len(err.Error()))
			}
		})
	}
}
