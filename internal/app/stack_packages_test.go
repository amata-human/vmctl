// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package app

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

type countingDeviceRegistry struct {
	deviceregistry.Client
	calls int
}

func (r *countingDeviceRegistry) Pull(ctx context.Context, ref name.Reference, p deviceartifact.Platform) (deviceartifact.Bundle, error) {
	r.calls++
	return r.Client.Pull(ctx, ref, p)
}

type countingFirmwareRegistry struct {
	firmwareregistry.Client
	arches  []string
	failure error
}

func (r *countingFirmwareRegistry) Pull(ctx context.Context, ref name.Reference, p firmwareartifact.Platform) (firmwareartifact.Bundle, error) {
	r.arches = append(r.arches, p.Architecture)
	if r.failure != nil {
		return firmwareartifact.Bundle{}, r.failure
	}
	return r.Client.Pull(ctx, ref, p)
}

func TestStackPullRemotePackages(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	deviceRef, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/device:v1", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	firmwareRef, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/firmware:v1", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	dr, fr := &countingDeviceRegistry{}, &countingFirmwareRegistry{}
	db, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dr.Push(t.Context(), deviceRef, []deviceartifact.Bundle{db}, false); err != nil {
		t.Fatal(err)
	}
	var bundles []firmwareartifact.Bundle
	for _, arch := range []string{"amd64", "arm64"} {
		b, err := firmwaretest.Bundle(arch)
		if err != nil {
			t.Fatal(err)
		}
		bundles = append(bundles, b)
	}
	if _, err := fr.Push(t.Context(), firmwareRef, bundles, false); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(t.TempDir())
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	cfg := StackServiceConfig{HostArchitecture: "amd64", Devices: &device.Service{Store: store, Packages: &devicepackage.Service{Store: store, Registry: dr, Platform: db.Metadata.Platform}}, FirmwarePackages: &firmwarepackage.Service{Store: store, Registry: fr}}
	config := publishingConfig(map[string]vmstack.VMConfig{
		"a": {Image: "local", Arch: "amd64", FirmwareImage: &vmstack.FirmwareImageConfig{Image: firmwareRef.Name()}, Devices: map[string]vmstack.VMDeviceConfig{"nic": {Source: "nic", Port: "left"}}},
		"b": {Image: "local", Arch: "arm64", FirmwareImage: &vmstack.FirmwareImageConfig{Image: firmwareRef.Name()}},
		"c": {Image: "local", Arch: "x86_64", FirmwareImage: &vmstack.FirmwareImageConfig{Image: firmwareRef.Name()}},
	})
	config.Devices = map[string]vmstack.DeviceConfig{"nic": {Image: deviceRef.Name()}, "unused": {Image: deviceRef.Name()}, "local": {Build: t.TempDir()}}
	service := NewStackService(cfg)
	for range 2 {
		response, err := service.Pull(t.Context(), StackPullRequest{Config: config})
		if err != nil {
			t.Fatal(err)
		}
		if len(response.Packages) != 3 {
			t.Fatalf("packages=%+v", response.Packages)
		}
		for _, p := range response.Packages {
			if p.Digest == "" {
				t.Fatalf("missing digest: %+v", p)
			}
		}
	}
	if dr.calls != 2 || len(fr.arches) != 4 {
		t.Fatalf("device pulls=%d firmware pulls=%v", dr.calls, fr.arches)
	}
	dr.calls = 0
	fr.arches = nil
	response, err := service.Pull(t.Context(), StackPullRequest{Config: config, Targets: []string{"b"}})
	if err != nil {
		t.Fatal(err)
	}
	if dr.calls != 0 || len(fr.arches) != 1 || fr.arches[0] != "arm64" || len(response.Packages) != 1 {
		t.Fatalf("selection: %+v, %d, %v", response, dr.calls, fr.arches)
	}
	// An unbound remote declaration is still part of a full stack pull.
	config.VMs["a"] = vmstack.VMConfig{Image: "local"}
	dr.calls = 0
	if _, err := service.Pull(t.Context(), StackPullRequest{Config: config}); err != nil {
		t.Fatal(err)
	}
	if dr.calls != 1 {
		t.Fatalf("unbound package pulls=%d", dr.calls)
	}
	// Durable device transfer is reported even if the subsequent firmware fails.
	failure := errors.New("registry offline")
	fr.failure = failure
	response, err = service.Pull(t.Context(), StackPullRequest{Config: config})
	if !errors.Is(err, failure) || len(response.Packages) != 1 || response.Packages[0].Kind != "device" {
		t.Fatalf("partial=%+v err=%v", response, err)
	}

	// Digest references are pulled as immutable references, not rewritten to tags.
	fr.failure = nil
	deviceDigest := response.Packages[0].Digest
	config.Devices = map[string]vmstack.DeviceConfig{"nic": {Image: deviceRef.Context().Digest(deviceDigest).Name()}}
	response, err = service.Pull(t.Context(), StackPullRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if response.Packages[0].Digest != deviceDigest || response.Packages[0].Reference != config.Devices["nic"].Image {
		t.Fatalf("digest pull=%+v", response.Packages)
	}
	// Firmware is cached and reported even if guest-machine compatibility fails.
	vm := config.VMs["b"]
	vm.MachineType = "unsupported-board"
	config.VMs["b"] = vm
	response, err = service.Pull(t.Context(), StackPullRequest{Config: config, Targets: []string{"b"}})
	if err == nil || len(response.Packages) != 1 || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("incompatible firmware: %+v %v", response, err)
	}
	devices, err := store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	machines, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 0 || len(machines) != 0 {
		t.Fatal("pull created runtime resources")
	}
}

func TestStackPullPackagePreflightBeforeImages(t *testing.T) {
	config := publishingConfig(map[string]vmstack.VMConfig{"a": {Image: "registry.example/base:v1", FirmwareImage: &vmstack.FirmwareImageConfig{Image: "registry.example/firmware:v1"}}})
	calls := 0
	service := NewStackService(StackServiceConfig{PullImage: func(context.Context, PullImageRequest) (PullImageResponse, error) {
		calls++
		return PullImageResponse{}, nil
	}})
	_, err := service.Pull(t.Context(), StackPullRequest{Config: config})
	if err == nil || calls != 0 {
		t.Fatalf("err=%v image pulls=%d", err, calls)
	}
}
