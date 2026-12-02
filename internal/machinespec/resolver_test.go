// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestResolveAppliesImageAndExplicitPrecedence(t *testing.T) {
	imageReady := &domain.ProbeSpec{Provider: "ssh", Timeout: domain.ProbeDuration(time.Second), Command: []string{"ready"}}
	overrideReady := &domain.ProbeSpec{Provider: "http", Port: 8080, SuccessStatuses: []int{200}}
	input := Input{
		ID: "machine-id", Name: "node", Stack: "demo", Source: SourceStack, VsockCID: 42,
		Image: &domain.Image{
			ID: "image-id", Tag: "demo/base", Hash: "sha256:image", Arch: "x86_64",
			CPUModel: "qemu64", CPUs: 2, MemoryMiB: 1024, BootOnceNetwork: true, SSHUser: "image-user",
			Probes: &domain.ProbeRegistration{Version: 1, Readiness: imageReady},
		},
		ImageSource:  SourceStack,
		NICs:         []domain.MachineNIC{{NetworkID: "network-id", NetworkName: "service", MAC: "02:00:00:00:00:01"}},
		Publications: []domain.PortPublication{{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}},
		Overrides: Overrides{
			Arch: "x86_64", CPUModel: "max", SMBIOSManufacturer: "Nvidia", SMBIOSProduct: "BlueField-3 DPU", SMBIOSSerial: "MT020000010003", NICModel: "virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom", Firmware: "/usr/share/OVMF/OVMF.fd", CPUs: 8, MemoryMiB: 4096, AllowEgress: true, Source: SourceStack,
			Environment:   map[string]string{"SHARED": "stack-secret", "TOKEN": "guest-secret"},
			ProbeOverride: &domain.ProbeOverride{Version: 1, Readiness: overrideReady},
		},
	}
	resolved, err := Resolve(input)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Image != (ImageIdentity{ID: "image-id", Tag: "demo/base", Hash: "sha256:image"}) {
		t.Fatalf("image identity = %#v", resolved.Image)
	}
	if resolved.Arch != "x86_64" || resolved.CPUs != 8 || resolved.MemoryMiB != 4096 ||
		resolved.MachineType != "" || resolved.CPUModel != "max" || resolved.SMBIOSManufacturer != "Nvidia" || resolved.SMBIOSProduct != "BlueField-3 DPU" || resolved.SMBIOSSerial != "MT020000010003" || resolved.NICModel != "virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom" || resolved.Firmware != "/usr/share/OVMF/OVMF.fd" {
		t.Fatalf("hardware = %#v", resolved)
	}
	if !resolved.AllowEgress || !resolved.BootOnceNetwork || resolved.SSHUser != "image-user" || resolved.VsockCID != 42 {
		t.Fatalf("runtime defaults = %#v", resolved)
	}
	if resolved.Environment["SHARED"] != "stack-secret" || resolved.Environment["TOKEN"] != "guest-secret" {
		t.Fatalf("environment = %#v", resolved.Environment)
	}
	if resolved.Probes == nil || resolved.Probes.Readiness == nil || resolved.Probes.Readiness.Provider != "http" {
		t.Fatalf("probes = %#v", resolved.Probes)
	}
	wantSources := map[Field]Source{
		FieldImage: SourceStack, FieldArch: SourceStack,
		FieldSMBIOSManufacturer: SourceStack, FieldSMBIOSProduct: SourceStack, FieldSMBIOSSerial: SourceStack, FieldNICModel: SourceStack, FieldFirmware: SourceStack,
		FieldCPUs: SourceStack, FieldMemory: SourceStack, FieldMachineType: SourcePlatform, FieldCPUModel: SourceStack,
		FieldAllowEgress: SourceStack, FieldProbes: SourceStack,
	}
	for field, want := range wantSources {
		if got := resolved.Provenance.Fields[field]; got != want {
			t.Fatalf("source for %q = %q, want %q", field, got, want)
		}
	}
	if resolved.Provenance.Environment["SHARED"] != SourceStack {
		t.Fatalf("environment sources = %#v", resolved.Provenance.Environment)
	}
	provenance := fmt.Sprintf("%#v", resolved.Provenance)
	if strings.Contains(provenance, "stack-secret") || strings.Contains(provenance, "guest-secret") {
		t.Fatalf("provenance retained environment values: %s", provenance)
	}
}

func TestResolveRetainsImageResources(t *testing.T) {
	resolved, err := Resolve(Input{
		ID: "machine-id", Name: "node", Source: SourceCommand,
		Image: &domain.Image{ID: "image-id", Tag: "base", Arch: "x86_64", CPUModel: "qemu64", CPUs: 2, MemoryMiB: 1024},
		NICs:  []domain.MachineNIC{{NetworkName: "default"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.CPUModel != "qemu64" || resolved.CPUs != 2 || resolved.MemoryMiB != 1024 || resolved.Provenance.Fields[FieldCPUModel] != SourceImage || resolved.Provenance.Fields[FieldCPUs] != SourceImage || resolved.Provenance.Fields[FieldMemory] != SourceImage {
		t.Fatalf("resolved resources/sources = %d/%d %#v", resolved.CPUs, resolved.MemoryMiB, resolved.Provenance.Fields)
	}
	if resolved.NICs[0].AttachmentID != "default" || resolved.NICs[0].Slot != 0 {
		t.Fatalf("canonical NIC = %#v", resolved.NICs[0])
	}
}

func TestResolveUsesHostArchitectureAndNormalizesOverrides(t *testing.T) {
	resolved, err := Resolve(Input{ID: "machine-id", Name: "native", HostArchitecture: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Arch != "aarch64" || resolved.Provenance.Fields[FieldArch] != SourcePlatform {
		t.Fatalf("host architecture/source = %q/%q", resolved.Arch, resolved.Provenance.Fields[FieldArch])
	}

	resolved, err = Resolve(Input{
		ID: "machine-id", Name: "emulated", HostArchitecture: "arm64", Source: SourceCommand,
		Overrides: Overrides{Arch: "x86", Source: SourceCommand},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Arch != "x86_64" || resolved.Provenance.Fields[FieldArch] != SourceCommand {
		t.Fatalf("override architecture/source = %q/%q", resolved.Arch, resolved.Provenance.Fields[FieldArch])
	}
}

func TestResolveRejectsImageArchitectureMismatch(t *testing.T) {
	_, err := Resolve(Input{
		ID: "machine-id", Name: "node", HostArchitecture: "amd64",
		Image: &domain.Image{Tag: "arm/base", Arch: "aarch64", CPUs: 1, MemoryMiB: 512},
	})
	want := "machine architecture does not match its image\n" +
		"  machine: node\n" +
		"  selected architecture: x86_64\n" +
		"  image: arm/base\n" +
		"  image architecture: aarch64\n" +
		"  hint: select aarch64 for this machine or use an image built for x86_64"
	if err == nil || err.Error() != want {
		t.Fatalf("Resolve error = %q, want %q", err, want)
	}
}

func TestResolveRejectsUnsupportedArchitectureExactly(t *testing.T) {
	_, err := Resolve(Input{ID: "machine-id", Name: "node", HostArchitecture: "amd64", Overrides: Overrides{Arch: "mips"}})
	want := "machine architecture is not supported\n" +
		"  machine: node\n" +
		"  received architecture: mips\n" +
		"  supported architectures: host, x86_64, aarch64\n" +
		"  system error: unsupported machine architecture: mips"
	if err == nil || err.Error() != want {
		t.Fatalf("Resolve error = %q, want %q", err, want)
	}
}

func TestResolveRejectsSMBIOSOptionInjection(t *testing.T) {
	_, err := Resolve(Input{
		ID: "machine-id", Name: "node",
		Overrides: Overrides{SMBIOSProduct: "BlueField-3 DPU,serial=forged"},
	})
	want := "SMBIOS product is invalid\n" +
		"  machine: node\n" +
		"  received product: BlueField-3 DPU,serial=forged\n" +
		"  hint: use a single SMBIOS product string without commas or newlines"
	if err == nil || err.Error() != want {
		t.Fatalf("Resolve error = %q, want %q", err, want)
	}
}

func TestResolveRejectsSMBIOSManufacturerOptionInjection(t *testing.T) {
	_, err := Resolve(Input{
		ID: "machine-id", Name: "node",
		Overrides: Overrides{SMBIOSManufacturer: "Nvidia,product=forged"},
	})
	want := "SMBIOS manufacturer is invalid\n" +
		"  machine: node\n" +
		"  received manufacturer: Nvidia,product=forged\n" +
		"  hint: use a single SMBIOS manufacturer string without commas or newlines"
	if err == nil || err.Error() != want {
		t.Fatalf("Resolve error = %q, want %q", err, want)
	}
}

func TestResolveRejectsSMBIOSSerialOptionInjection(t *testing.T) {
	_, err := Resolve(Input{
		ID: "machine-id", Name: "node",
		Overrides: Overrides{SMBIOSSerial: "MT020000010003,uuid=forged"},
	})
	want := "SMBIOS serial is invalid\n" +
		"  machine: node\n" +
		"  received serial: MT020000010003,uuid=forged\n" +
		"  hint: use a single SMBIOS serial string without commas or newlines"
	if err == nil || err.Error() != want {
		t.Fatalf("Resolve error = %q, want %q", err, want)
	}
}

func TestResolveHasNoManagedNICQuota(t *testing.T) {
	nics := make([]domain.MachineNIC, 64)
	for i := range nics {
		nics[i] = domain.MachineNIC{NetworkID: fmt.Sprint(i), NetworkName: fmt.Sprintf("net-%d", i)}
	}
	resolved, err := Resolve(Input{ID: "node", Name: "node", NICs: nics})
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved.NICs) != 64 || resolved.NICs[63].Slot != 63 {
		t.Fatalf("NICs: %+v", resolved.NICs)
	}
}

func TestResolveReportsCurrentCrossFieldDiagnostics(t *testing.T) {
	tests := []struct {
		name  string
		input Input
		want  string
		cause error
	}{
		{
			name:  "resources",
			input: Input{ID: "id", Name: "node", Image: &domain.Image{Tag: "base", CPUs: 0, MemoryMiB: 512}, NICs: []domain.MachineNIC{{NetworkName: "default"}}},
			want:  "machine resources are invalid\n  machine: node\n  resolved CPUs: 0\n  resolved memory: 512 MiB\n  expected: CPUs and memory greater than zero\n  system error: invalid machine resources",
			cause: ErrInvalidResources,
		},
		{
			name:  "publishing without egress",
			input: Input{ID: "id", Name: "node", Image: &domain.Image{Tag: "base", CPUs: 1, MemoryMiB: 512}, NICs: []domain.MachineNIC{{NetworkName: "default"}}, Publications: []domain.PortPublication{{HostPort: 8080}}},
			want:  "port publishing requires an egress NIC\n  machine: node\n  hint: add '--allow-egress' when creating or running the machine",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Resolve(test.input)
			if err == nil || err.Error() != test.want {
				t.Fatalf("Resolve error = %q, want %q", err, test.want)
			}
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Fatalf("Resolve error = %v, want cause %v", err, test.cause)
			}
			if test.name == "resources" && !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
				t.Fatalf("Resolve error code = %v, want corrupt image metadata", err)
			}
		})
	}
}

func TestResolveCopiesMutableInputs(t *testing.T) {
	probe := &domain.ProbeSpec{Provider: "ssh", Command: []string{"true"}, SuccessStatuses: []int{200}}
	input := Input{
		ID: "id", Name: "node",
		Image: &domain.Image{Tag: "base", CPUs: 1, MemoryMiB: 512, Probes: &domain.ProbeRegistration{Version: 1, Readiness: probe}},
		NICs:  []domain.MachineNIC{{NetworkName: "default", MAC: "02:00:00:00:00:01"}},
		Overrides: Overrides{
			Environment: map[string]string{"TOKEN": "override"},
		},
	}
	resolved, err := Resolve(input)
	if err != nil {
		t.Fatal(err)
	}
	resolved.NICs[0].MAC = "changed"
	resolved.Environment["TOKEN"] = "changed"
	resolved.ImageProbes.Readiness.Command[0] = "changed"
	if input.NICs[0].MAC == "changed" || input.Overrides.Environment["TOKEN"] == "changed" ||
		input.Image.Probes.Readiness.Command[0] == "changed" {
		t.Fatal("resolved specification aliases mutable input")
	}
	if reflect.DeepEqual(resolved.NICs, input.NICs) {
		t.Fatal("mutation did not exercise copied NIC storage")
	}
}

func TestResolveMachineTypeOverride(t *testing.T) {
	for _, machineType := range []string{"", "virt,virtualization=on"} {
		input := Input{ID: "id", Name: "nested", HostArchitecture: "aarch64", Source: SourceStack,
			Overrides: Overrides{MachineType: machineType, Source: SourceStack}}
		resolved, err := Resolve(input)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.MachineType != machineType {
			t.Fatalf("machine type = %q, want %q", resolved.MachineType, machineType)
		}
		wantSource := SourcePlatform
		if machineType != "" {
			wantSource = SourceStack
		}
		if resolved.Provenance.Fields[FieldMachineType] != wantSource {
			t.Fatal("incorrect machine type provenance")
		}
	}
}

func TestResolveMemoryMerge(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		spec, err := Resolve(Input{Name: "node", Overrides: Overrides{MemoryMergeDisabled: disabled, Source: SourceStack}})
		if err != nil {
			t.Fatal(err)
		}
		if spec.MemoryMergeDisabled != disabled {
			t.Fatalf("memory merge disabled=%t want=%t", spec.MemoryMergeDisabled, disabled)
		}
		wantSource := SourcePlatform
		if disabled {
			wantSource = SourceStack
		}
		if got := spec.Provenance.Fields[FieldMemoryMerge]; got != wantSource {
			t.Fatalf("disabled=%t provenance=%v want=%v", disabled, got, wantSource)
		}
		machine := domain.Machine{MemoryMergeDisabled: !disabled}
		spec = ResolvedMachineSpec{MemoryMergeDisabled: disabled}
		if got := MachineDifferences(spec, machine); !reflect.DeepEqual(got, []Field{FieldMemoryMerge}) {
			t.Fatalf("differences=%v", got)
		}
	}
}

func TestResolveHugeTLBBacking(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		spec, err := Resolve(Input{Name: "node", Overrides: Overrides{HugetlbBacked: enabled, Source: SourceStack}})
		if err != nil {
			t.Fatal(err)
		}
		if spec.HugetlbBacked != enabled {
			t.Fatalf("HugeTLB=%t want=%t", spec.HugetlbBacked, enabled)
		}
		machine := domain.Machine{HugetlbBacked: !enabled}
		spec = ResolvedMachineSpec{HugetlbBacked: enabled}
		if got := MachineDifferences(spec, machine); len(got) == 0 || !reflect.DeepEqual(got, []Field{FieldHugetlbBacked}) {
			t.Fatalf("differences=%v", got)
		}
	}
}

func TestResolveNetbootProtocols(t *testing.T) {
	for _, test := range []struct {
		protocols, want []string
	}{
		{nil, nil},
		{[]string{domain.NetbootProtocolHTTP}, []string{domain.NetbootProtocolHTTP}},
		// PXE and HTTP together are the firmware default, in either order.
		{[]string{domain.NetbootProtocolPXE, domain.NetbootProtocolHTTP}, nil},
		{[]string{domain.NetbootProtocolHTTP, domain.NetbootProtocolPXE}, nil},
	} {
		spec, err := Resolve(Input{Name: "dpu", Overrides: Overrides{NetbootProtocols: test.protocols, Source: SourceStack}})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(spec.NetbootProtocols, test.want) {
			t.Fatalf("protocols=%v resolved=%v want=%v", test.protocols, spec.NetbootProtocols, test.want)
		}
		wantSource := SourcePlatform
		if test.want != nil {
			wantSource = SourceStack
		}
		if got := spec.Provenance.Fields[FieldNetbootProtocols]; got != wantSource {
			t.Fatalf("protocols=%v provenance=%s want=%s", test.protocols, got, wantSource)
		}
		// The default shows no drift against a machine created without the field;
		// a restricted set drifts from it.
		differences := MachineDifferences(spec, domain.Machine{})
		if drifted := slices.Contains(differences, FieldNetbootProtocols); drifted != (test.want != nil) {
			t.Fatalf("protocols=%v differences=%v", test.protocols, differences)
		}
	}
}

func TestResolveTPM(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		spec, err := Resolve(Input{Name: "node", Overrides: Overrides{TPM: enabled, Source: SourceStack}})
		if err != nil {
			t.Fatal(err)
		}
		if spec.TPM != enabled {
			t.Fatalf("TPM=%t want=%t", spec.TPM, enabled)
		}
		machine := domain.Machine{TPM: !enabled}
		spec = ResolvedMachineSpec{TPM: enabled}
		if got := MachineDifferences(spec, machine); !reflect.DeepEqual(got, []Field{FieldTPM}) {
			t.Fatalf("differences=%v", got)
		}
	}
}
