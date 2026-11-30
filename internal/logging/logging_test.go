// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package logging

import (
	"bytes"
	"strings"
	"testing"
)

func TestNewFiltersDebugRecordsByConfiguredLevel(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		level     Level
		wantDebug bool
	}{
		{name: "debug", level: LevelDebug, wantDebug: true},
		{name: "info", level: LevelInfo, wantDebug: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var output bytes.Buffer
			logger, err := New(&output, testCase.level)
			if err != nil {
				t.Fatal(err)
			}
			logger.DebugContext(t.Context(), "runtime identity observed", "pid", 4242)
			contains := strings.Contains(output.String(), "runtime identity observed") && strings.Contains(output.String(), "pid=4242")
			if contains != testCase.wantDebug {
				t.Fatalf("debug output = %q, want enabled %t", output.String(), testCase.wantDebug)
			}
		})
	}
}

func TestParseLevelNormalizesAndRejectsUnsupportedValues(t *testing.T) {
	level, err := ParseLevel(" DEBUG ")
	if err != nil || level != LevelDebug {
		t.Fatalf("ParseLevel() = %q, %v", level, err)
	}
	if _, err := ParseLevel("trace"); err == nil {
		t.Fatal("ParseLevel(trace) succeeded")
	}
}

func TestWithLoggerSelectsContextScopedLevel(t *testing.T) {
	var output bytes.Buffer
	logger, err := New(&output, LevelDebug)
	if err != nil {
		t.Fatal(err)
	}
	Debug(WithLogger(t.Context(), logger), "scoped runtime identity", "pid", 4242)
	if !strings.Contains(output.String(), "scoped runtime identity") || !strings.Contains(output.String(), "pid=4242") {
		t.Fatalf("context logger output = %q", output.String())
	}
}
