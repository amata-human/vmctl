// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestDeviceInstanceOutput(t *testing.T) {
	store := state.MustNew(t.TempDir())
	defer closeTestStore(t, store)
	for _, dev := range []domain.VirtualDevice{
		{ID: "ab-one", Name: "lab/one", Stack: "lab"},
		{ID: "ab-two", Name: "lab/two", Stack: "lab"},
	} {
		if err := store.AddDevice(t.Context(), dev); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		c := NewWithRuntimeFactory(&out, &stderr, func(context.Context, app.Scope) (app.Runtime, error) {
			return app.Runtime{StateDir: store.Dir(), Devices: &device.Service{Store: store}, Close: func() error { return nil }}, nil
		})
		if code := c.Run(t.Context(), append([]string{"--state-dir", store.Dir(), "device"}, args...)); code != 0 {
			t.Fatalf("%v exited %d: %s", args, code, stderr.String())
		}
		return out.String()
	}
	var single domain.VirtualDevice
	if err := json.Unmarshal([]byte(run("inspect", "ab-o")), &single); err != nil || single.Name != "lab/one" {
		t.Fatalf("single device = %q, %v", single.Name, err)
	}
	for _, args := range [][]string{{"list"}, {"inspect", "ab-one", "lab/two", "--format", "json"}} {
		var devices []domain.VirtualDevice
		if err := json.Unmarshal([]byte(run(args...)), &devices); err != nil || len(devices) != 2 || devices[0].Name != "lab/one" || devices[1].Name != "lab/two" {
			t.Fatalf("%v = %+v, %v", args, devices, err)
		}
	}
	for _, args := range [][]string{{"ls", "--format", "text"}, {"inspect", "--format", "text", "ab-o", "ab-t"}} {
		output := run(args...)
		if !strings.Contains(output, "STATE") || !strings.Contains(output, "lab/one") || !strings.Contains(output, "lab/two") {
			t.Fatalf("%v output = %q", args, output)
		}
	}
}

func TestPackageListRejectsConflictingFormats(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	c := NewWithRuntimeFactory(&stdout, &stderr, func(context.Context, app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: dir, Close: func() error { return nil }}, nil
	})
	args := []string{"--state-dir", dir, "device", "package", "list", "--json", "--format", "text"}
	want := "vm: package list output options are incompatible\n  command: vm device package list\n  options: --format text, --json\n  hint: choose one output format\n"
	if code := c.Run(t.Context(), args); code != 2 || stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("package list exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
