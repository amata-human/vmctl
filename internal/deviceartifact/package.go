// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package deviceartifact defines the versioned, compiler-independent device package.
package deviceartifact

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

const (
	Schema               = "vm.device/registry/v1"
	ArtifactType         = "application/vnd.vmctl.device.v1"
	ConfigMediaType      = "application/vnd.vmctl.device.config.v1+json"
	LayerMediaType       = "application/vnd.vmctl.device.layer.v1.tar+" + compress.Format
	LegacyLayerMediaType = "application/vnd.vmctl.device.layer.v1.tar+" + compress.LegacyFormat
	MaxConfigSize        = 64 << 10
	MaxLibrarySize       = 64 << 20
	MaxLayerSize         = MaxLibrarySize + (1 << 20)
)

type Platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
}

// NativeFrontend describes the QEMU features required by a package release.
func NativeFrontend(d device.Descriptor) string {
	frontend := "vmctl-pci-v2"
	if d.HasUSBEndpoint() {
		frontend += "+usb-v1"
	}
	if d.HasI2CTarget() {
		frontend += "+i2c-v1"
	}
	return frontend
}

type Runtime struct {
	NativeABI int      `json:"native_abi"`
	Frontend  string   `json:"frontend"`
	QEMU      []string `json:"qemu_versions"`
}

type Libc struct {
	Name           string `json:"name"`
	MinimumVersion string `json:"minimum_version"`
}

type Library struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type Metadata struct {
	Schema             string                  `json:"schema"`
	Name               string                  `json:"name"`
	Version            string                  `json:"version"`
	Platform           Platform                `json:"platform"`
	Runtime            Runtime                 `json:"runtime"`
	Libc               Libc                    `json:"libc"`
	GuestArchitectures []string                `json:"guest_architectures"`
	GuestMachines      []string                `json:"guest_machines"`
	Device             domain.DeviceDescriptor `json:"device"`
	Library            Library                 `json:"library"`
}

// Bundle has verified content and the immutable registry manifest selecting it.
type Bundle struct {
	Metadata Metadata
	Config   []byte
	Manifest []byte
	Library  []byte
	Digest   string
}

type Entry struct {
	Reference   string   `json:"reference,omitempty"`
	Digest      string   `json:"digest"`
	Metadata    Metadata `json:"metadata"`
	LibraryPath string   `json:"-"`
}

var version = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
var libcVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)

// ValidName delegates to the device SDK, which owns the descriptor rules.
func ValidName(name string) bool { return device.ValidName(name) }

// ValidateDescriptor delegates to the device SDK.
func ValidateDescriptor(d domain.DeviceDescriptor) error { return device.ValidateDescriptor(d) }

// ValidatePort delegates to the device SDK.
func ValidatePort(p device.PCIInterface) error { return device.ValidatePort(p) }

// ValidatePCIInterface delegates to the device SDK.
func ValidatePCIInterface(p device.PCIInterface) error { return device.ValidatePCIInterface(p) }

func Invalid(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Cause: cause}
}

func (m Metadata) Validate() error {
	if m.Schema != Schema {
		return Invalid("device package schema is unsupported", nil)
	}
	if !ValidName(m.Name) || !version.MatchString(m.Version) || m.Device.Name != m.Name {
		return Invalid("device package requires a device name and release version", nil)
	}
	if m.Platform.OS != "linux" || (m.Platform.Architecture != "amd64" && m.Platform.Architecture != "arm64") {
		return Invalid("device package requires a Linux amd64 or arm64 platform", nil)
	}
	// v1 deliberately supports portable CPU baselines only. Never silently select
	// an artifact that requires CPU features the consumer has not checked.
	if (m.Platform.Architecture == "amd64" && m.Platform.Variant != "v1") || (m.Platform.Architecture == "arm64" && m.Platform.Variant != "v8") {
		return Invalid("device package requires the amd64 v1 or arm64 v8 CPU baseline", nil)
	}
	requiredFrontend := NativeFrontend(m.Device)
	if m.Runtime.NativeABI != 2 || m.Runtime.Frontend != requiredFrontend || len(m.Runtime.QEMU) == 0 {
		return Invalid("device package requires native ABI 2 and the "+requiredFrontend+" frontend", nil)
	}
	for _, v := range m.Runtime.QEMU {
		if !version.MatchString(v) {
			return Invalid("device package QEMU version is invalid", nil)
		}
	}
	if m.Libc.Name != "glibc" || !libcVersion.MatchString(m.Libc.MinimumVersion) {
		return Invalid("device package requires a minimum glibc version", nil)
	}
	machines := slices.Clone(m.GuestMachines)
	if i := slices.Index(machines, "ast2600-evb"); i >= 0 && (m.Device.HasUSBEndpoint() || m.Device.HasI2CTarget()) && slices.Contains(m.GuestArchitectures, "aarch64") {
		machines = slices.Delete(machines, i, i+1)
	}
	if m.Device.OnlyI2CTargets() {
		if !slices.Equal(m.GuestArchitectures, []string{"aarch64"}) || !slices.Equal(m.GuestMachines, []string{"ast2600-evb"}) {
			return Invalid("I2C-only device packages require the aarch64 ast2600-evb guest platform", nil)
		}
	} else if !validGuestPlatforms(m.GuestArchitectures, machines) {
		return Invalid("device package requires x86_64 q35 or aarch64 virt guest platforms without duplicates", nil)
	}
	if err := ValidateDescriptor(m.Device); err != nil {
		return err
	}
	if !ValidDigest(m.Library.Digest) || m.Library.Size <= 0 || m.Library.Size > MaxLibrarySize {
		return Invalid("device package library digest or size is invalid", nil)
	}
	return nil
}

func validGuestPlatforms(architectures, machines []string) bool {
	if len(architectures) == 0 || len(architectures) > 2 || len(machines) != len(architectures) {
		return false
	}
	seen := make(map[string]bool)
	for _, arch := range architectures {
		if seen[arch] || (arch != "x86_64" && arch != "aarch64") {
			return false
		}
		seen[arch] = true
		machine := "q35"
		if arch == "aarch64" {
			machine = "virt"
		}
		if !slices.Contains(machines, machine) {
			return false
		}
	}
	return true
}

func CheckGuest(m Metadata, architecture, machine string) error {
	platform, err := domain.ParseRequestedPlatform(architecture, machine)
	if err != nil {
		return err
	}
	machine = platform.Machine
	constraints, err := domain.ParsePlatformConstraints(m.GuestArchitectures, m.GuestMachines)
	if err != nil {
		return err
	}
	if !constraints.Accepts(platform) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device package is incompatible with this guest", Fields: []diagnostic.Field{{Label: "guest architecture", Value: architecture}, {Label: "guest machine", Value: machine}, {Label: "supported architectures", Value: strings.Join(m.GuestArchitectures, ", ")}, {Label: "supported machines", Value: strings.Join(m.GuestMachines, ", ")}}}
	}
	return nil
}

func Decode(data []byte) (Metadata, error) {
	var m Metadata
	if len(data) == 0 || len(data) > MaxConfigSize {
		return m, Invalid("device package metadata exceeds the supported size", nil)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, Invalid("device package metadata is invalid", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return m, Invalid("device package metadata has trailing data", err)
	}
	return m, m.Validate()
}

func Digest(data []byte) string {
	h := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(h[:])
}

func ValidDigest(digest string) bool {
	if len(digest) != 71 || !strings.HasPrefix(digest, "sha256:") {
		return false
	}
	for _, c := range digest[7:] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func ValidateLibrary(m Metadata, data []byte) error {
	if int64(len(data)) != m.Library.Size || Digest(data) != m.Library.Digest {
		return Invalid("device package library does not match its declared digest and size", nil)
	}
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return Invalid("device package library is not a valid ELF shared library", err)
	}
	// NewFile has no owned file descriptor and therefore needs no Close.
	machine := elf.EM_X86_64
	if m.Platform.Architecture == "arm64" {
		machine = elf.EM_AARCH64
	}
	if f.Type != elf.ET_DYN || f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Machine != machine {
		return Invalid("device package library does not match its host platform", nil)
	}
	return nil
}

func CheckHost(m Metadata, os, architecture string) error {
	if m.Platform.OS != os || m.Platform.Architecture != architecture {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device package is incompatible with this host", Fields: []diagnostic.Field{{Label: "package platform", Value: m.Platform.OS + "/" + m.Platform.Architecture}, {Label: "host platform", Value: os + "/" + architecture}}}
	}
	return nil
}

func CompatibleRelease(a, b Metadata) bool {
	// Platform-specific libc and library digests may differ across variants.
	return a.Name == b.Name && a.Version == b.Version && a.Runtime.Frontend == b.Runtime.Frontend && a.Runtime.NativeABI == b.Runtime.NativeABI && slices.Equal(a.Runtime.QEMU, b.Runtime.QEMU) && slices.Equal(a.GuestArchitectures, b.GuestArchitectures) && slices.Equal(a.GuestMachines, b.GuestMachines) && a.Device.ABI == b.Device.ABI && a.Device.Name == b.Device.Name && a.Device.Filesystem == b.Device.Filesystem && maps.EqualFunc(a.Device.Ports, b.Device.Ports, func(a, b device.PCIInterface) bool {
		return sameOptionalValue(a.I2C, b.I2C) && a.USBEndpoint == b.USBEndpoint && a.USBParameter == b.USBParameter && a.Chip == b.Chip && a.PCI == b.PCI && slices.Equal(a.BARs, b.BARs) && a.DMA == b.DMA && a.Events == b.Events && a.NoINTx == b.NoINTx && a.MSIXVectors == b.MSIXVectors && a.DeferredReady == b.DeferredReady && sameOptionalValue(a.SRIOV, b.SRIOV) && a.PCIVendorBytes == b.PCIVendorBytes && a.PCIVPDBytes == b.PCIVPDBytes && a.PCIROMBytes == b.PCIROMBytes
	})
}

func EncodeLayer(data []byte, settings ...compress.Settings) ([]byte, error) {
	var out bytes.Buffer
	gz, err := compress.NewWriter(&out, settings...)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "device.so", Mode: 0600, Size: int64(len(data))}); err != nil {
		return nil, errors.Join(err, tw.Close(), gz.Close())
	}
	if _, err := tw.Write(data); err != nil {
		return nil, errors.Join(err, tw.Close(), gz.Close())
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func DecodeLayer(m Metadata, data []byte, formats ...string) (_ []byte, returnErr error) {
	format := ""
	if len(formats) > 1 {
		return nil, Invalid("device package layer declares multiple compression formats", nil)
	}
	if len(formats) == 1 {
		format = formats[0]
	}
	gz, err := compress.NewReader(bytes.NewReader(data), format)
	if err != nil {
		return nil, Invalid("device package layer compression is invalid", err)
	}
	defer func() { returnErr = errors.Join(returnErr, gz.Close()) }()
	tr := tar.NewReader(io.LimitReader(gz, MaxLibrarySize+(1<<20)))
	h, err := tr.Next()
	if err != nil {
		return nil, Invalid("device package library entry is missing", err)
	}
	if h.Name != "device.so" || h.Typeflag != tar.TypeReg || h.Size != m.Library.Size {
		return nil, Invalid("device package layer must contain one regular device.so file", nil)
	}
	library, err := io.ReadAll(io.LimitReader(tr, MaxLibrarySize+1))
	if err != nil {
		return nil, Invalid("device package library cannot be read", err)
	}
	if _, err := tr.Next(); err != io.EOF {
		return nil, Invalid("device package layer contains additional entries or invalid trailing data", err)
	}
	// Force compression checksum verification without permitting an unbounded trailer.
	if tail, err := io.ReadAll(io.LimitReader(gz, 1<<20)); err != nil {
		return nil, Invalid("device package layer checksum is invalid", err)
	} else if len(tail) != 0 {
		return nil, Invalid("device package layer has trailing data", nil)
	}
	if err := ValidateLibrary(m, library); err != nil {
		return nil, err
	}
	return library, nil
}

func Encode(m Metadata) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, Invalid("device package metadata cannot be encoded", err)
	}
	if len(b) > MaxConfigSize {
		return nil, Invalid("device package metadata exceeds the supported size", fmt.Errorf("maximum %d bytes", MaxConfigSize))
	}
	return b, nil
}

func sameOptionalValue[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
