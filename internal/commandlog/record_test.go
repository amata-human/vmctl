// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package commandlog

import (
	"os"
	"testing"
)

func TestDebugDirectoryRejectsUnexpectedOwner(t *testing.T) {
	directory := t.TempDir()
	_, _, err := secureDirectory(directory, os.Geteuid()+1)
	if err == nil || debugProblem(err) != "debug directory is not owned by the current user" {
		t.Fatalf("owner error = %v", err)
	}
}

func TestCaptureBoundsOutputAndKeepsBothEnds(t *testing.T) {
	buffer := NewBuffer(10)
	if _, err := buffer.Write([]byte("0123456789ABC")); err != nil {
		t.Fatal(err)
	}
	if _, err := buffer.Write([]byte("XYZ")); err != nil {
		t.Fatal(err)
	}
	got := buffer.Snapshot()
	if string(got.Data) != "01234BCXYZ" || got.Total != 16 || got.PrefixBytes != 5 || !got.Truncated {
		t.Fatalf("capture = %#v", got)
	}
}
