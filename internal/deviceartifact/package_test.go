// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
)

func fixture(t *testing.T) deviceartifact.Bundle {
	t.Helper()
	b, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPackageMetadataAndPayload(t *testing.T) {
	b := fixture(t)
	m, err := deviceartifact.Decode(b.Config)
	if err != nil {
		t.Fatal(err)
	}
	layer, err := deviceartifact.EncodeLayer(b.Library)
	if err != nil {
		t.Fatal(err)
	}
	library, err := deviceartifact.DecodeLayer(m, layer)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(library, b.Library) {
		t.Fatal("library changed")
	}
	if err := deviceartifact.CheckHost(m, "linux", "arm64"); err == nil || err.Error() != "device package is incompatible with this host\n  package platform: linux/amd64\n  host platform: linux/arm64" {
		t.Fatalf("host diagnostic = %v", err)
	}
}

func TestPackageRejectsIncompatibleMetadata(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*deviceartifact.Metadata)
		want   string
	}{
		{"schema", func(m *deviceartifact.Metadata) { m.Schema = "future" }, "device package schema is unsupported"},
		{"ABI", func(m *deviceartifact.Metadata) { m.Runtime.NativeABI = 99 }, "device package requires native ABI 2 and the vmctl-pci-v2 frontend"},
		{"ISA", func(m *deviceartifact.Metadata) { m.Platform.Architecture = "riscv64" }, "device package requires a Linux amd64 or arm64 platform"},
		{"CPU", func(m *deviceartifact.Metadata) { m.Platform.Variant = "v3" }, "device package requires the amd64 v1 or arm64 v8 CPU baseline"},
		{"libc", func(m *deviceartifact.Metadata) { m.Libc.MinimumVersion = "" }, "device package requires a minimum glibc version"},
		{"size", func(m *deviceartifact.Metadata) { m.Library.Size = deviceartifact.MaxLibrarySize + 1 }, "device package library digest or size is invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t)
			tc.change(&b.Metadata)
			if err := b.Metadata.Validate(); err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %s", err, tc.want)
			}
		})
	}
}

func TestPackageRejectsModifiedAndWrongArchitectureLibrary(t *testing.T) {
	b := fixture(t)
	b.Library[30] ^= 1
	if err := deviceartifact.ValidateLibrary(b.Metadata, b.Library); err == nil || err.Error() != "device package library does not match its declared digest and size" {
		t.Fatalf("error=%v", err)
	}
	b = fixture(t)
	b.Metadata.Platform.Architecture = "arm64"
	if err := deviceartifact.ValidateLibrary(b.Metadata, b.Library); err == nil || err.Error() != "device package library does not match its host platform" {
		t.Fatalf("error=%v", err)
	}
}

func TestPackageRejectsUnsafeArchiveEntries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  byte
		extra bool
	}{{"../device.so", tar.TypeReg, false}, {"device.so", tar.TypeSymlink, false}, {"device.so", tar.TypeReg, true}} {
		t.Run(tc.name+string(tc.kind), func(t *testing.T) {
			b := fixture(t)
			var out bytes.Buffer
			gz := gzip.NewWriter(&out)
			tw := tar.NewWriter(gz)
			h := &tar.Header{Name: tc.name, Typeflag: tc.kind, Mode: 0600, Size: int64(len(b.Library))}
			if tc.kind == tar.TypeSymlink {
				h.Size = 0
				h.Linkname = "/tmp/elsewhere"
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if h.Size != 0 {
				if _, err := tw.Write(b.Library); err != nil {
					t.Fatal(err)
				}
			}
			if tc.extra {
				if err := tw.WriteHeader(&tar.Header{Name: "extra", Typeflag: tar.TypeReg}); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := deviceartifact.DecodeLayer(b.Metadata, out.Bytes()); err == nil {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
}

func TestMetadataRejectsUnknownAndTrailingFields(t *testing.T) {
	b := fixture(t)
	for _, data := range [][]byte{append(append([]byte{}, b.Config...), []byte(` {}`)...), []byte(strings.Replace(string(b.Config), `"schema":`, `"unknown":true,"schema":`, 1))} {
		if _, err := deviceartifact.Decode(data); err == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
}
