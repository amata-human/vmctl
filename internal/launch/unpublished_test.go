// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package launch

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestEmptyPIDAfterFailedLaunchCanBeRecovered(t *testing.T) {
	spec := daemonSpec(t)
	if err := os.WriteFile(spec.PIDFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateExisting(spec.IdentityPath, spec.PIDFile); err != nil {
		t.Fatal(err)
	}
	if running, err := Running(t.Context(), spec.IdentityPath); err != nil || running {
		t.Fatalf("running=%v error=%v", running, err)
	}
	if err := Stop(t.Context(), spec.IdentityPath); err != nil {
		t.Fatal(err)
	}
	cleanupProcess(t, spec)
	if err := Launch(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
}

func TestUnpublishedPIDRefusesAnInFlightProcess(t *testing.T) {
	for _, argument := range []string{"/runtime/passt.pid", "--pid=/runtime/passt.pid"} {
		t.Run(argument, func(t *testing.T) {
			procRoot := t.TempDir()
			directory := filepath.Join(procRoot, "4242")
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "cmdline"), []byte("passt\x00--pid\x00"+argument+"\x00"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := validateUnpublishedPID("/runtime/passt.pid", procRoot); !diagnostic.IsCode(err, diagnostic.CodeConflict) {
				t.Fatalf("unrecorded launch was not fenced: %v", err)
			}
			if err := validateUnpublishedPID("/runtime/other.pid", procRoot); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnpublishedPIDInspectionFailsClosed(t *testing.T) {
	procRoot := t.TempDir()
	directory := filepath.Join(procRoot, "4242", "cmdline")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := validateUnpublishedPID("/runtime/passt.pid", procRoot); err == nil {
		t.Fatal("unreadable process inventory accepted")
	}
}

func TestMalformedPIDIsNotAnUnpublishedPID(t *testing.T) {
	for _, data := range []string{" ", "garbage", "0", "-1"} {
		t.Run(data, func(t *testing.T) {
			spec := daemonSpec(t)
			if err := os.WriteFile(spec.PIDFile, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := ValidateExisting(spec.IdentityPath, spec.PIDFile); err == nil {
				t.Fatal("malformed PID accepted")
			}
		})
	}
}
