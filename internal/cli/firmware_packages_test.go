// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestFirmwarePackageCommandsRoundTrip(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	repository := strings.TrimPrefix(server.URL, "http://") + "/firmware/simple"
	store, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	b, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "package.json"), b.Config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "firmware.bin"), b.Firmware, 0600); err != nil {
		t.Fatal(err)
	}
	packages := &firmwarepackage.Service{Store: store, Registry: firmwareregistry.Client{}, Platform: b.Metadata.Platform}
	factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: store.Dir(), FirmwarePackages: packages, Close: func() error { return nil }}, nil
	}
	run := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		c := NewWithRuntimeFactory(&stdout, &stderr, factory)
		if code := c.Run(t.Context(), append([]string{"--state-dir", store.Dir(), "firmware"}, args...)); code != 0 {
			t.Fatalf("%v code=%d stderr=%s", args, code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr=%s", stderr.String())
		}
		return stdout.String()
	}
	// Package publication and consumption must not execute compilers or Docker.
	t.Setenv("PATH", t.TempDir())
	digest := strings.TrimSpace(run("package", "push", directory, repository+":1.0.0"))
	if !firmwareartifact.ValidDigest(digest) {
		t.Fatalf("push output=%s", digest)
	}
	if got := strings.TrimSpace(run("package", "pull", "--arch", "x86_64", repository+"@"+digest)); got != digest {
		t.Fatalf("pull output=%s", got)
	}
	for _, args := range [][]string{{"package", "list", "--format", "json"}, {"list", repository, "--json"}} {
		var entries []firmwareartifact.Entry
		if err := json.Unmarshal([]byte(run(args...)), &entries); err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Metadata.Name != "uefi" || entries[0].Metadata.Version != "1.0.0" {
			t.Fatalf("entries=%+v", entries)
		}
	}
	output := run("list")
	for _, part := range []string{"NAME", "VERSION", "GUEST", "MACHINES", "uefi", "1.0.0", "amd64", digest} {
		if !strings.Contains(output, part) {
			t.Fatalf("table missing %s: %s", part, output)
		}
	}
	server.Close()
	packages.Registry = nil
	if output := run("package", "ls", "--format", "text"); !strings.Contains(output, "uefi") {
		t.Fatal("offline list lost package")
	}
}

func TestFirmwarePackageCommandUsage(t *testing.T) {
	for _, args := range [][]string{{"firmware", "pull"}, {"firmware", "push", "only-one"}, {"firmware", "pull", "not-a-registry"}, {"firmware", "push", "source", "nvcr.io/org/firmware@sha256:" + strings.Repeat("a", 64)}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			dir := t.TempDir()
			factory := func(_ context.Context, _ app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: dir, Close: func() error { return nil }}, nil
			}
			c := NewWithRuntimeFactory(&stdout, &stderr, factory)
			if code := c.Run(t.Context(), append([]string{"--state-dir", dir}, args...)); code == 0 {
				t.Fatal("invalid command accepted")
			}
			if stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("stdout/stderr=%s/%s", stdout.String(), stderr.String())
			}
		})
	}
}
