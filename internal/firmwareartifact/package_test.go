// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package firmwareartifact_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
)

func TestLayerRoundTripAndRejectUnsafeEntries(t *testing.T) {
	b, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	layer, err := firmwareartifact.EncodeLayer(b.Firmware)
	if err != nil {
		t.Fatal(err)
	}
	got, err := firmwareartifact.DecodeLayer(b.Metadata, layer)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, b.Firmware) {
		t.Fatal("payload changed")
	}
	for _, header := range []*tar.Header{
		{Name: "../firmware.bin", Typeflag: tar.TypeReg, Size: int64(len(b.Firmware))},
		{Name: "firmware.bin", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		{Name: "firmware.bin", Typeflag: tar.TypeReg, Size: int64(len(b.Firmware)) + 1},
	} {
		var out bytes.Buffer
		gz := gzip.NewWriter(&out)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := tw.Write(make([]byte, header.Size)); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(tw.Close(), gz.Close()); err != nil {
			t.Fatal(err)
		}
		if _, err := firmwareartifact.DecodeLayer(b.Metadata, out.Bytes()); err == nil {
			t.Fatalf("accepted header %+v", header)
		}
	}
	if _, err := firmwareartifact.DecodeLayer(b.Metadata, layer[:len(layer)-4]); err == nil {
		t.Fatal("truncated layer accepted")
	}
}
func TestMetadataRejectsInvalidAndUnknownFields(t *testing.T) {
	b, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		strings.Replace(string(b.Config), `"schema":`, `"unknown":42,"schema":`, 1),
		string(b.Config) + " {}",
		strings.Replace(string(b.Config), `"unknown"`, `"linux"`, 1),
		strings.Replace(string(b.Config), `"q35"`, `"q35","q35"`, 1),
		strings.Replace(string(b.Config), `"amd64"`, `"riscv64"`, 1),
	} {
		if _, err := firmwareartifact.Decode([]byte(data)); err == nil {
			t.Fatalf("accepted %s", data)
		}
	}
	err = firmwareartifact.CheckGuest(b.Metadata, "aarch64", "")
	const want = "firmware package is incompatible with this guest\n  guest architecture: arm64\n  guest machine: virt\n  package architecture: amd64\n  supported machines: q35"
	if err == nil || err.Error() != want {
		t.Fatalf("diagnostic=%v", err)
	}
}

func TestCheckGuestAcceptsPinnedMachineFamilies(t *testing.T) {
	for _, tc := range []struct {
		name, arch, machine, supported string
		wantError                      bool
	}{
		{"arm family", "arm64", "virt-11.1", "virt", false},
		{"arm alias and options", "aarch64", "virt-11.1,gic-version=3", "virt", false},
		{"x86 family", "amd64", "pc-q35-11.1", "q35", false},
		{"exact version", "arm64", "virt-11.1", "virt-11.1", false},
		{"different explicit version", "arm64", "virt-11.1", "virt-11.0", true},
		{"different family", "arm64", "virt-11.1", "q35", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arch := tc.arch
			if arch == "aarch64" {
				arch = "arm64"
			}
			b, err := firmwaretest.Bundle(arch)
			if err != nil {
				t.Fatal(err)
			}
			b.Metadata.GuestMachines = []string{tc.supported}
			err = firmwareartifact.CheckGuest(b.Metadata, tc.arch, tc.machine)
			if (err != nil) != tc.wantError {
				t.Fatalf("CheckGuest(%s, %s), supported %s: %v", tc.arch, tc.machine, tc.supported, err)
			}
		})
	}
}
