// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestDeviceQEMUVersionWarningOutput(t *testing.T) {
	event := app.Event{Kind: app.EventDeviceQEMUVersionMismatch, Err: &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "device image QEMU version does not match",
		Fields: []diagnostic.Field{{Label: "machine", Value: "lab/host0"}, {Label: "device", Value: "lab/simple0"}, {Label: "image digest", Value: "sha256:fixture"}, {Label: "required QEMU versions", Value: "9.2.4, 9.2.5"}, {Label: "selected QEMU version", Value: "10.0.0"}},
		Hint:   "use a QEMU version listed by the device image, with the vmctl-pci frontend",
	}}
	var stdout, stderr bytes.Buffer
	if err := newTestCLI(&stdout, &stderr).emitApplicationEvent(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	want := "warning: device image QEMU version does not match\n  machine: lab/host0\n  device: lab/simple0\n  image digest: sha256:fixture\n  required QEMU versions: 9.2.4, 9.2.5\n  selected QEMU version: 10.0.0\n  hint: use a QEMU version listed by the device image, with the vmctl-pci frontend\n"
	if stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("stdout = %q, stderr = %q, want %q", stdout.String(), stderr.String(), want)
	}
	cause := errors.New("broken stderr")
	if err := newTestCLI(&stdout, failingWriter{err: cause}).emitApplicationEvent(t.Context(), event); !errors.Is(err, cause) {
		t.Fatalf("warning write error = %v", err)
	}
}
