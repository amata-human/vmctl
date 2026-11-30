// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package firmwareartifact defines the versioned boot firmware package.
package firmwareartifact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

const (
	Schema          = "vm.firmware/registry/v1"
	ArtifactType    = "application/vnd.vmctl.firmware.v1"
	ConfigMediaType = "application/vnd.vmctl.firmware.config.v1+json"
	LayerMediaType  = "application/vnd.vmctl.firmware.layer.v1.tar+gzip"
	MaxConfigSize   = 64 << 10
	MaxFirmwareSize = 64 << 20
	MaxLayerSize    = MaxFirmwareSize + (1 << 20)
)

type Platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
}

type Firmware struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type Metadata struct {
	Schema        string   `json:"schema"`
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	Platform      Platform `json:"platform"`
	GuestMachines []string `json:"guest_machines"`
	Firmware      Firmware `json:"firmware"`
}

// Bundle has verified content and the immutable registry manifest selecting it.
type Bundle struct {
	Metadata Metadata
	Config   []byte
	Manifest []byte
	Firmware []byte
	Digest   string
}

type Entry struct {
	Reference    string   `json:"reference,omitempty"`
	Digest       string   `json:"digest"`
	Metadata     Metadata `json:"metadata"`
	FirmwarePath string   `json:"-"`
}

var localName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
var version = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

func ValidName(name string) bool { return localName.MatchString(name) }

func Invalid(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Cause: cause}
}

func (m Metadata) Validate() error {
	if m.Schema != Schema {
		return Invalid("firmware package schema is unsupported", nil)
	}
	if !ValidName(m.Name) || !version.MatchString(m.Version) {
		return Invalid("firmware package requires a name and release version", nil)
	}
	if m.Platform.OS != "unknown" || (m.Platform.Architecture != "amd64" && m.Platform.Architecture != "arm64") || m.Platform.Variant != "" {
		return Invalid("firmware package requires an unknown/amd64 or unknown/arm64 guest platform without a variant", nil)
	}
	if len(m.GuestMachines) == 0 {
		return Invalid("firmware package requires supported guest machines", nil)
	}
	seen := map[string]bool{}
	for _, machine := range m.GuestMachines {
		if !ValidName(machine) || seen[machine] {
			return Invalid("firmware package guest machines are invalid or duplicated", nil)
		}
		seen[machine] = true
	}
	if !ValidDigest(m.Firmware.Digest) || m.Firmware.Size <= 0 || m.Firmware.Size > MaxFirmwareSize {
		return Invalid("firmware package payload digest or size is invalid", nil)
	}
	return nil
}

// CheckRequestedGuest rejects impossible selections while allowing an unresolved
// family alias to defer an exact-version constraint until stack-up preflight.
func CheckRequestedGuest(m Metadata, architecture, machine string) error {
	return checkGuest(m, architecture, machine, true)
}

func CheckGuest(m Metadata, architecture, machine string) error {
	return checkGuest(m, architecture, machine, false)
}

func checkGuest(m Metadata, architecture, machine string, requested bool) error {
	platform, err := domain.ParseRequestedPlatform(architecture, machine)
	if err != nil {
		return err
	}
	architecture = OCIArchitecture(platform.Architecture)
	machine = platform.Machine
	constraints, err := domain.ParsePlatformConstraints([]string{m.Platform.Architecture}, m.GuestMachines)
	if err != nil {
		return err
	}
	if !constraints.Accepts(platform) && !(requested && constraints.MayAccept(platform)) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "firmware package is incompatible with this guest", Fields: []diagnostic.Field{{Label: "guest architecture", Value: architecture}, {Label: "guest machine", Value: machine}, {Label: "package architecture", Value: m.Platform.Architecture}, {Label: "supported machines", Value: strings.Join(m.GuestMachines, ", ")}}}
	}
	return nil
}

func OCIArchitecture(architecture string) string {
	switch architecture {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	default:
		return architecture
	}
}

func Decode(data []byte) (Metadata, error) {
	var m Metadata
	if len(data) == 0 || len(data) > MaxConfigSize {
		return m, Invalid("firmware package metadata exceeds the supported size", nil)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, Invalid("firmware package metadata is invalid", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return m, Invalid("firmware package metadata has trailing data", err)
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

func ValidateFirmware(m Metadata, data []byte) error {
	if int64(len(data)) != m.Firmware.Size || Digest(data) != m.Firmware.Digest {
		return Invalid("firmware package payload does not match its declared digest and size", nil)
	}
	return nil
}

func CheckPlatform(m Metadata, os, architecture string) error {
	if m.Platform.OS != os || m.Platform.Architecture != architecture {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "firmware package is incompatible with the requested guest architecture", Fields: []diagnostic.Field{{Label: "package architecture", Value: m.Platform.Architecture}, {Label: "guest architecture", Value: architecture}}}
	}
	return nil
}

func CompatibleRelease(a, b Metadata) bool { return a.Name == b.Name && a.Version == b.Version }

func EncodeLayer(data []byte) ([]byte, error) {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "firmware.bin", Mode: 0600, Size: int64(len(data))}); err != nil {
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

func DecodeLayer(m Metadata, data []byte) (_ []byte, returnErr error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, Invalid("firmware package layer is not gzip data", err)
	}
	defer func() { returnErr = errors.Join(returnErr, gz.Close()) }()
	tr := tar.NewReader(io.LimitReader(gz, MaxFirmwareSize+(1<<20)))
	h, err := tr.Next()
	if err != nil {
		return nil, Invalid("firmware package payload entry is missing", err)
	}
	if h.Name != "firmware.bin" || h.Typeflag != tar.TypeReg || h.Size != m.Firmware.Size {
		return nil, Invalid("firmware package layer must contain one regular firmware.bin file", nil)
	}
	firmware, err := io.ReadAll(io.LimitReader(tr, MaxFirmwareSize+1))
	if err != nil {
		return nil, Invalid("firmware package payload cannot be read", err)
	}
	if _, err := tr.Next(); err != io.EOF {
		return nil, Invalid("firmware package layer contains additional entries or invalid trailing data", err)
	}
	// Force gzip footer verification without permitting an unbounded trailer.
	if tail, err := io.ReadAll(io.LimitReader(gz, 1<<20)); err != nil {
		return nil, Invalid("firmware package layer checksum is invalid", err)
	} else if len(tail) != 0 {
		return nil, Invalid("firmware package layer has trailing data", nil)
	}
	if err := ValidateFirmware(m, firmware); err != nil {
		return nil, err
	}
	return firmware, nil
}

func Encode(m Metadata) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, Invalid("firmware package metadata cannot be encoded", err)
	}
	if len(b) > MaxConfigSize {
		return nil, Invalid("firmware package metadata exceeds the supported size", fmt.Errorf("maximum %d bytes", MaxConfigSize))
	}
	return b, nil
}
