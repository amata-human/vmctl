// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestQEMUVersionWarningsMatchPinnedImage(t *testing.T) {
	s, ref, stop := imageService(t)
	d, err := s.EnsureImage(t.Context(), "lab", "simple0", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	// Refreshing a mutable tag must not replace the attached image's requirements.
	b, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	b.Metadata.Runtime.QEMU = []string{"10.0.0", "10.0.1"}
	b.Config, err = deviceartifact.Encode(b.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Packages.Registry.Push(t.Context(), ref, []deviceartifact.Bundle{b}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Packages.Pull(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	newDevice, err := s.EnsureImage(t.Context(), "other", "simple0", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	stop()
	s.Packages.Registry = nil
	for _, tc := range []struct {
		name, version string
		device        domain.VirtualDevice
		mismatch      bool
	}{
		{"original match", "9.2.4", d, false},
		{"original mismatch", "10.0.0", d, true},
		{"patch mismatch", "9.2.5", d, true},
		{"prerelease mismatch", "9.2.4-rc1", d, true},
		{"second allowed version", "10.0.1", newDevice, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			machine := domain.Machine{Name: "lab/host0", Arch: "x86_64", Devices: []domain.DeviceAttachment{{DeviceID: tc.device.ID}, {DeviceID: tc.device.ID}}}
			warnings, err := s.QEMUVersionWarnings(t.Context(), machine, func(_ context.Context, arch string) (string, error) {
				calls++
				if arch != machine.Arch {
					t.Fatalf("probed architecture = %q", arch)
				}
				return tc.version, nil
			})
			if err != nil || calls != 1 {
				t.Fatalf("probe calls = %d, error = %v", calls, err)
			}
			if !tc.mismatch {
				if len(warnings) != 0 {
					t.Fatalf("matching version warned: %v", warnings)
				}
				return
			}
			want := "device image QEMU version does not match\n  machine: lab/host0\n  device: lab/simple0\n  image digest: " + d.ImageDigest + "\n  required QEMU versions: 9.2.4\n  selected QEMU version: " + tc.version + "\n  hint: use a QEMU version listed by the device image, with the vmctl-pci frontend"
			if len(warnings) != 1 || warnings[0].Error() != want {
				t.Fatalf("warnings = %v, want %s", warnings, want)
			}
		})
	}
}

func TestQEMUVersionWarningsSkipMachinesWithoutDeviceImages(t *testing.T) {
	s, source := testService(t)
	for _, bindings := range [][]domain.DeviceAttachment{nil, {{DeviceID: source.ID}}} {
		warnings, err := s.QEMUVersionWarnings(t.Context(), domain.Machine{Devices: bindings}, func(context.Context, string) (string, error) {
			t.Fatal("QEMU was probed without an image requirement")
			return "", nil
		})
		if err != nil || len(warnings) != 0 {
			t.Fatalf("warnings = %v, error = %v", warnings, err)
		}
	}
}

func TestQEMUVersionWarningsDoNotInventMismatchWhenProbeFails(t *testing.T) {
	s, ref, _ := imageService(t)
	d, err := s.EnsureImage(t.Context(), "lab", "simple0", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("QEMU cannot be inspected")
	warnings, err := s.QEMUVersionWarnings(t.Context(), domain.Machine{Arch: "amd64", Devices: []domain.DeviceAttachment{{DeviceID: d.ID}}}, func(context.Context, string) (string, error) {
		return "", cause
	})
	if !errors.Is(err, cause) || len(warnings) != 0 {
		t.Fatalf("warnings = %v, error = %v", warnings, err)
	}
}

func TestDeviceGuestCompatibilityUsesPinnedPackageBeforeProbingQEMU(t *testing.T) {
	s, ref, _ := imageService(t)
	d, err := s.EnsureImage(t.Context(), "lab", "simple0", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{Arch: "arm64", Devices: []domain.DeviceAttachment{{DeviceID: d.ID}}}
	warnings, err := s.QEMUVersionWarnings(t.Context(), machine, func(context.Context, string) (string, error) {
		t.Fatal("QEMU version was probed for an unsupported guest")
		return "", nil
	})
	want := "device package is incompatible with this guest\n  guest architecture: aarch64\n  guest machine: virt\n  supported architectures: x86_64\n  supported machines: q35"
	if err == nil || err.Error() != want || len(warnings) != 0 {
		t.Fatalf("guest diagnostic = %v, warnings = %v", err, warnings)
	}
}

func TestDeviceARMGuestCompatibilitySurvivesTagRefresh(t *testing.T) {
	s, ref, stop := imageService(t)
	b, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	b.Metadata.GuestArchitectures, b.Metadata.GuestMachines = []string{"aarch64"}, []string{"virt"}
	b.Config, err = deviceartifact.Encode(b.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Packages.Registry.Push(t.Context(), ref, []deviceartifact.Bundle{b}, true); err != nil {
		t.Fatal(err)
	}
	d, err := s.EnsureImage(t.Context(), "lab", "simple0", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	// Refresh the tag to an x86-only release. Existing devices retain their
	// original guest support even when the registry is no longer reachable.
	b, err = devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Packages.Registry.Push(t.Context(), ref, []deviceartifact.Bundle{b}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Packages.Pull(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	stop()
	s.Packages.Registry = nil
	for _, machineType := range []string{"", "virt", "virt,gic-version=3"} {
		calls := 0
		machine := domain.Machine{Arch: "arm64", MachineType: machineType, Devices: []domain.DeviceAttachment{{DeviceID: d.ID}}}
		warnings, err := s.QEMUVersionWarnings(t.Context(), machine, func(_ context.Context, arch string) (string, error) {
			calls++
			if arch != "arm64" {
				t.Fatalf("probed architecture = %q", arch)
			}
			return "9.2.4", nil
		})
		if err != nil || len(warnings) != 0 || calls != 1 {
			t.Fatalf("%q: warnings=%v, calls=%d, error=%v", machineType, warnings, calls, err)
		}
	}
}
