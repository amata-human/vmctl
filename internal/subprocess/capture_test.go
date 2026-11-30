// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package subprocess

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestFailureCapturePrecedesOutputWriterFailure(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			t.Setenv(DebugDirectoryEnvironment, "")
			cause := errors.New("client output failed")
			spec := Spec{
				Operation: "test failure capture", Executable: "sh",
				Arguments: []string{"-c", "printf 'nested tool diagnostic\\n'"},
				Stdout:    io.Discard, Stderr: io.Discard, CaptureOutput: true,
			}
			if stream == "stdout" {
				spec.Stdout = rejectingWriter{err: cause}
			} else {
				spec.Arguments[1] += " >&2"
				spec.Stderr = rejectingWriter{err: cause}
			}
			err := Run(t.Context(), spec)
			var failure *Failure
			if !errors.Is(err, cause) || !errors.As(err, &failure) {
				t.Fatalf("failure = %v, want original output-writer cause", err)
			}
			if !strings.Contains(failure.Output, "nested tool diagnostic") {
				t.Fatalf("captured output = %q", failure.Output)
			}
		})
	}
}
