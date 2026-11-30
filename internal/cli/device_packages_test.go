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
	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestDevicePackageCommandsRoundTrip(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	repository := strings.TrimPrefix(server.URL, "http://") + "/devices/simple"
	store, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	b, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "package.json"), b.Config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "device.so"), b.Library, 0600); err != nil {
		t.Fatal(err)
	}
	packages := &devicepackage.Service{Store: store, Registry: deviceregistry.Client{}, Platform: b.Metadata.Platform}
	factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: store.Dir(), DevicePackages: packages, Close: func() error { return nil }}, nil
	}
	run := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		c := NewWithRuntimeFactory(&stdout, &stderr, factory)
		if code := c.Run(t.Context(), append([]string{"--state-dir", store.Dir()}, args...)); code != 0 {
			t.Fatalf("%v code=%d stderr=%s", args, code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr=%s", stderr.String())
		}
		return stdout.String()
	}
	// Package publication and consumption must not execute compilers or Docker.
	t.Setenv("PATH", t.TempDir())
	digest := strings.TrimSpace(run("device", "package", "push", directory, repository+":1.0.0"))
	if !deviceartifact.ValidDigest(digest) {
		t.Fatalf("push output=%s", digest)
	}
	if got := strings.TrimSpace(run("devices", "pull", repository+"@"+digest)); got != digest {
		t.Fatalf("pull output=%s", got)
	}
	for _, args := range [][]string{{"device", "package", "list", "--format", "json"}, {"devices", "list", repository, "--json"}} {
		var entries []deviceartifact.Entry
		if err := json.Unmarshal([]byte(run(args...)), &entries); err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Metadata.Name != "simple" || entries[0].Metadata.Version != "1.0.0" || entries[0].Metadata.Runtime.QEMU[0] != "9.2.4" {
			t.Fatalf("entries=%+v", entries)
		}
	}
	output := run("devices", "list")
	for _, part := range []string{"NAME", "VERSION", "HOST", "ABI", "QEMU", "simple", "1.0.0", "linux/amd64/v1", digest} {
		if !strings.Contains(output, part) {
			t.Fatalf("table missing %s: %s", part, output)
		}
	}
	server.Close()
	packages.Registry = nil
	if output := run("device", "package", "ls", "--format", "text"); !strings.Contains(output, "simple") {
		t.Fatal("offline list lost package")
	}
}

func TestDeviceBuildCommandCachesAndTagsPackage(t *testing.T) {
	store, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	sources := devicetest.Sources{}
	source, _ := sources.Add(t, devicetest.Simple())
	platform := devicepackage.HostPlatform()
	platform.OS = "linux" // The fixture compiler produces Linux ELF on every host.
	packages := &devicepackage.Service{Store: store, Platform: platform, Compiler: sources}
	factory := func(_ context.Context, _ app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: store.Dir(), DevicePackages: packages, Close: func() error { return nil }}, nil
	}
	run := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		c := NewWithRuntimeFactory(&stdout, &stderr, factory)
		if code := c.Run(t.Context(), append([]string{"--state-dir", store.Dir()}, args...)); code != 0 {
			t.Fatalf("%v code=%d stderr=%s", args, code, stderr.String())
		}
		return stdout.String()
	}
	t.Chdir(filepath.Dir(source))
	digest := strings.TrimSpace(run("device", "package", "build", filepath.Base(source), "--tag", "localhost/simple:dev", "--version", "1.2.3"))
	if !deviceartifact.ValidDigest(digest) {
		t.Fatalf("build output=%q", digest)
	}
	var entries []deviceartifact.Entry
	if err := json.Unmarshal([]byte(run("devices", "list", "--json")), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Digest != digest || entries[0].Reference != "localhost/simple:dev" || entries[0].Metadata.Version != "1.2.3" {
		t.Fatalf("entries=%+v", entries)
	}
}

func TestDevicePackageCommandUsage(t *testing.T) {
	for _, args := range [][]string{{"devices", "build"}, {"devices", "build", "source", "--tag", "nvcr.io/org/device@sha256:" + strings.Repeat("a", 64)}, {"devices", "pull"}, {"devices", "push", "only-one"}, {"devices", "pull", "not-a-registry"}, {"devices", "push", "source", "nvcr.io/org/device@sha256:" + strings.Repeat("a", 64)}} {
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
