// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package devicetest supplies in-memory, non-executable ELF fixtures for package tests.
package devicetest

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func Bundle(architecture string) (deviceartifact.Bundle, error) {
	library := make([]byte, 64)
	copy(library, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(library[16:], 3)
	machine, variant := uint16(62), "v1"
	if architecture == "arm64" {
		machine, variant = 183, "v8"
	}
	binary.LittleEndian.PutUint16(library[18:], machine)
	binary.LittleEndian.PutUint32(library[20:], 1)
	binary.LittleEndian.PutUint16(library[52:], 64)
	metadata := deviceartifact.Metadata{
		Schema: deviceartifact.Schema, Name: "simple", Version: "1.0.0",
		Platform:           deviceartifact.Platform{OS: "linux", Architecture: architecture, Variant: variant},
		Runtime:            deviceartifact.Runtime{NativeABI: 2, Frontend: "vmctl-pci-v2", QEMU: []string{"9.2.4"}},
		Libc:               deviceartifact.Libc{Name: "glibc", MinimumVersion: "2.35"},
		GuestArchitectures: []string{"x86_64"}, GuestMachines: []string{"q35"},
		Device:  domain.DeviceDescriptor{ABI: 2, Name: "simple", Ports: Ports("left", "right")},
		Library: deviceartifact.Library{Digest: deviceartifact.Digest(library), Size: int64(len(library))},
	}
	config, err := deviceartifact.Encode(metadata)
	return deviceartifact.Bundle{Metadata: metadata, Library: library, Config: config}, err
}

// Ports supplies a fresh one-BAR interface for each named fixture port.
func Ports(names ...string) map[string]device.PCIInterface {
	ports := make(map[string]device.PCIInterface, len(names))
	for _, name := range names {
		ports[name] = device.PCIInterface{PCI: device.PCIIdentity{VendorID: 4660, DeviceID: 4592, ClassID: 0x0880, Revision: 0xff}, BARs: []uint64{4096}}
	}
	return ports
}

// Compiler stands in for the Go toolchain. Build writes a host-architecture
// ELF fixture whose trailing byte is Revision; Describe returns Descriptor.
type Compiler struct {
	Descriptor domain.DeviceDescriptor
	Revision   byte
	Builds     int
	// DuringBuild runs while compiling, for example to change inputs.
	DuringBuild func()
}

func (c *Compiler) Build(_ context.Context, _ godevice.Module, output string) error {
	c.Builds++
	if c.DuringBuild != nil {
		c.DuringBuild()
	}
	b, err := Bundle(runtime.GOARCH)
	if err != nil {
		return err
	}
	return os.WriteFile(output, append(b.Library, c.Revision), 0600)
}

func (c *Compiler) Describe(context.Context, godevice.Module) ([]byte, error) {
	return json.Marshal(c.Descriptor)
}

// Toolchain reports the fixture's source state as toolchain settings, so any
// change to Revision or Descriptor changes the build input hash.
func (c *Compiler) Toolchain(context.Context, string) (map[string]string, error) {
	descriptor, err := json.Marshal(c.Descriptor)
	if err != nil {
		return nil, err
	}
	return map[string]string{"fixture-revision": fmt.Sprint(c.Revision), "fixture-descriptor": string(descriptor)}, nil
}

// NewCompiler describes the simple fixture device with the named ports.
func NewCompiler(ports ...string) *Compiler {
	if len(ports) == 0 {
		ports = []string{"left", "right"}
	}
	d := Simple()
	d.Ports = Ports(ports...)
	return &Compiler{Descriptor: d}
}

// Sources routes each device source directory to its own fake compiler.
type Sources map[string]*Compiler

// compiler finds the fixture registered for source, or for the private copy
// of its module that the builder compiles, by its fixture.id marker.
func (s Sources) compiler(source string) (*Compiler, error) {
	for directory := source; ; directory = filepath.Dir(directory) {
		id, err := os.ReadFile(filepath.Join(directory, "fixture.id")) // #nosec G304 -- test fixture marker beside a test-created source
		if err == nil {
			if c, ok := s[string(id)]; ok {
				return c, nil
			}
		}
		if filepath.Dir(directory) == directory {
			return nil, fmt.Errorf("no fixture compiler for %s", source)
		}
	}
}

// Register makes directory, and copies of it, build with c.
func (s Sources) Register(t testing.TB, directory string, c *Compiler) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "fixture.id"), []byte(directory), 0600); err != nil {
		t.Fatal(err)
	}
	s[directory] = c
}

func (s Sources) Build(ctx context.Context, module godevice.Module, output string) error {
	c, err := s.compiler(module.Source)
	if err != nil {
		return err
	}
	return c.Build(ctx, module, output)
}

func (s Sources) Toolchain(ctx context.Context, source string) (map[string]string, error) {
	c, err := s.compiler(source)
	if err != nil {
		return nil, err
	}
	return c.Toolchain(ctx, source)
}

func (s Sources) Describe(ctx context.Context, module godevice.Module) ([]byte, error) {
	c, err := s.compiler(module.Source)
	if err != nil {
		return nil, err
	}
	return c.Describe(ctx, module)
}

// Add creates a source directory whose setup declares descriptor.
func (s Sources) Add(t testing.TB, descriptor domain.DeviceDescriptor) (string, *Compiler) {
	t.Helper()
	source := Module(t)
	s.Register(t, source, &Compiler{Descriptor: descriptor})
	return source, s[source]
}

// Module creates an empty device module directory.
func Module(t testing.TB) string {
	t.Helper()
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.com/fixture\n\ngo 1.26\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return source
}

// Simple describes the two-port simple fixture device.
func Simple() domain.DeviceDescriptor {
	return domain.DeviceDescriptor{ABI: 2, Name: "simple", Ports: Ports("left", "right")}
}
