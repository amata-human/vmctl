// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestStackPlatformPreflightBeforeResourceCreation(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	deviceRef, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/nic:v1", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	firmwareRef, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/uefi:v1", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	db, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	db.Metadata.Device.Filesystem = true
	db.Config, err = deviceartifact.Encode(db.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	dr, fr := deviceregistry.Client{}, firmwareregistry.Client{}
	if _, err := dr.Push(t.Context(), deviceRef, []deviceartifact.Bundle{db}, false); err != nil {
		t.Fatal(err)
	}
	fb, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	// Firmware requires a concrete version; validating the alias would fail.
	fb.Metadata.GuestMachines = []string{"pc-q35-11.1"}
	fb.Config, err = firmwareartifact.Encode(fb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fr.Push(t.Context(), firmwareRef, []firmwareartifact.Bundle{fb}, false); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{vmstack.FormatVersionV5, vmstack.FormatVersionV6, vmstack.FormatVersionV7} {
		t.Run(version, func(t *testing.T) {
			for _, failure := range []string{"runtime", "firmware", "device", "none"} {
				t.Run(failure, func(t *testing.T) {
					store := state.MustNew(t.TempDir())
					t.Cleanup(func() {
						if err := store.Close(); err != nil {
							t.Error(err)
						}
					})
					targets := vmstack.NewStackService(store, nil)
					platformCalls := 0
					buildCalls := 0
					runtimeFailure := errors.New("selected runtime unavailable")
					service := NewStackService(StackServiceConfig{
						BuildImage: func(_ context.Context, request BuildImageRequest) (ImageResponse, error) {
							buildCalls++
							return ImageResponse{Image: publishingImage(request.Tag)}, nil
						},
						HostArchitecture: "amd64", ResolveUpResolved: targets.ResolveUp, ResolveNetwork: store.ResolveNetwork,
						ResolveImage: func(_ context.Context, tag string) (domain.Image, error) {
							image := publishingImage(tag)
							if tag == "arm-base" {
								image.Arch = "aarch64"
							}
							return image, nil
						},
						Devices:          &device.Service{Store: store, Packages: &devicepackage.Service{Store: store, Registry: dr, Platform: db.Metadata.Platform}},
						FirmwarePackages: &firmwarepackage.Service{Store: store, Registry: fr},
						ResolvePlatform: func(_ context.Context, p domain.RequestedPlatform, _ *domain.QEMURuntime) (domain.ResolvedPlatform, error) {
							platformCalls++
							if platformCalls == 2 && failure == "runtime" {
								return domain.ResolvedPlatform{}, runtimeFailure
							}
							machine := "pc-q35-11.1"
							if platformCalls == 2 && failure == "firmware" {
								machine = "pc-q35-11.0"
							}
							if platformCalls == 2 && failure == "device" {
								p.Architecture = "aarch64"
								machine = "virt-11.1"
							}
							return domain.ResolvedPlatform{Requested: p, Machine: machine, Runtime: domain.QEMURuntime{MachineType: machine, BuildID: "selected-build", Version: "11.1.0", Directory: "/runtime"}}, nil
						},
					})
					second := vmstack.VMConfig{Image: "base", Arch: "amd64", Devices: map[string]vmstack.VMDeviceConfig{"nic": {Source: "nic", Port: "right"}}}
					if failure != "device" {
						second.FirmwareImage = &vmstack.FirmwareImageConfig{Image: firmwareRef.Name()}
					}
					if failure == "device" {
						second.Arch = "arm64"
						second.Image = "arm-base"
					}
					config := publishingConfig(map[string]vmstack.VMConfig{
						"a": {Image: "base", FirmwareImage: &vmstack.FirmwareImageConfig{Image: firmwareRef.Name()}, Devices: map[string]vmstack.VMDeviceConfig{"nic": {Source: "nic", Port: "left"}}},
						"b": second,
					})
					config.Version = version
					rebuild := version != vmstack.FormatVersionV7
					if rebuild {
						first := config.VMs["a"]
						first.ImageBuild = &vmstack.VMImageBuildConfig{Path: t.TempDir()}
						config.VMs["a"] = first
					}
					config.Networks = map[string]vmstack.NetworkConfig{"fabric": {MTU: 1500}}
					config.Devices = map[string]vmstack.DeviceConfig{"nic": {Image: deviceRef.Name()}}
					// Pull and build have intent, not concrete runtime identity. Neither may
					// reject a version-specific package merely because YAML uses an alias.
					if !rebuild {
						if _, err := service.Pull(t.Context(), StackPullRequest{Config: config}); err != nil {
							t.Fatal(err)
						}
					}
					application := stackApplication{config: StackServiceConfig{FirmwarePackages: &firmwarepackage.Service{Store: store, Registry: fr}, HostArchitecture: "amd64"}}
					if err := application.prepareFirmwareBuild(t.Context(), StackBuildRequest{Config: config}); err != nil {
						t.Fatal(err)
					}
					plan, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config, RebuildImages: rebuild})
					if failure == "none" {
						if err != nil {
							t.Fatal(err)
						}
						spec := plan.request.Machines["a"].Spec
						if spec.Platform == nil || spec.Platform.Requested.Machine != "q35" || spec.MachineType != "pc-q35-11.1" || spec.FirmwareDigest == "" {
							t.Fatalf("incomplete preflight: %+v", spec)
						}
						created := machineFromResolvedSpec(spec, time.Now())
						if created.QEMU == nil || created.QEMU.BuildID != "selected-build" {
							t.Fatalf("lost runtime identity: %+v", created)
						}
					} else {
						if err == nil {
							t.Fatal("incompatible later VM accepted")
						}
						if failure == "runtime" && !errors.Is(err, runtimeFailure) {
							t.Fatalf("lost cause: %v", err)
						}
					}
					if rebuild && buildCalls != 1 {
						t.Fatalf("rebuilt %d images", buildCalls)
					}
					if platformCalls != 2 {
						t.Fatalf("resolved %d platforms: %v", platformCalls, err)
					}
					devices, err := store.ListDevices(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if failure != "none" && len(devices) != 0 {
						t.Fatalf("preflight registered %d devices", len(devices))
					}
					if failure != "none" {
						entries, err := os.ReadDir(filepath.Join(store.Dir(), "devices"))
						if err != nil && !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
						if len(entries) != 0 {
							t.Fatalf("failed preflight left %d device directories", len(entries))
						}
					}
					if failure == "none" && len(devices) != 1 {
						t.Fatalf("successful preflight registered %d devices", len(devices))
					}
					machines, err := store.List(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					networks, err := store.ListNetworks(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if len(machines) != 0 || len(networks) != 0 {
						t.Fatalf("preflight created %d machines, %d networks", len(machines), len(networks))
					}
					if _, err := store.StackRegistration(t.Context(), config.Name); !errors.Is(err, identifier.ErrNotFound) {
						t.Fatalf("preflight registered stack: %v", err)
					}
				})
			}
		})
	}
}
