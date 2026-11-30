// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestImperativeAndStackMachineResolutionAreEquivalent(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "vm.yaml")
	config := `name: parity
vms:
  declarative:
    image: test/node
    cpus: 6
    memory_mib: 4096
    allow_egress: true
    nics:
      - network: default
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(directory, "state"))
	c.Reconciler, c.Network = nil, nil
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Backend = &fakeVMBackend{}
	publishMachineSpecImage(t, c.Store, "test/node", true)
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{
		"run", "--name", "imperative", "--cpus", "6", "--memory", "4096", "--allow-egress", "test/node",
	}); code != 0 {
		t.Fatalf("imperative run code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}

	imperative, err := c.Store.Resolve(t.Context(), "imperative")
	if err != nil {
		t.Fatal(err)
	}
	declarative, err := c.Store.Resolve(t.Context(), "declarative")
	if err != nil {
		t.Fatal(err)
	}
	keyField := guestenv.SSHAuthorizedKeyEnvironment
	if imperative.Env[keyField] == declarative.Env[keyField] {
		t.Fatal("stack reused the host SSH key")
	}
	for _, machine := range []domain.Machine{imperative, declarative} {
		id, err := c.Store.GuestSSHIdentity(t.Context(), machine)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(id.PublicKey) != machine.Env[keyField] {
			t.Fatal("guest does not authorize its selected SSH identity")
		}
	}
	got, want := comparableMachineSpec(imperative), comparableMachineSpec(declarative)
	got.Environment, want.Environment = maps.Clone(got.Environment), maps.Clone(want.Environment)
	delete(got.Environment, keyField)
	delete(want.Environment, keyField)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("imperative and stack specs differ apart from SSH identity:\nimperative: %#v\nstack:      %#v", got, want)
	}
}

func TestStackHardwareOverridesFlowToMachine(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "vm.yaml")
	config := `name: firmware
vms:
  node:
    image: test/node
    nic_model: virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom
    firmware: /usr/share/OVMF/OVMF.fd
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(directory, "state"))
	c.Reconciler, c.Network = nil, nil
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Backend = &fakeVMBackend{}
	publishMachineSpecImage(t, c.Store, "test/node", true)

	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := machine.Firmware, "/usr/share/OVMF/OVMF.fd"; got != want {
		t.Fatalf("machine firmware = %q, want %q", got, want)
	}
	if got, want := machine.NICModel, "virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom"; got != want {
		t.Fatalf("machine NIC model = %q, want %q", got, want)
	}
}

type comparableResolvedMachine struct {
	Image            string
	BackingImageHash string
	Arch             string
	MachineType      string
	CPUModel         string
	NICModel         string
	Firmware         string
	CPUs             int
	MemoryMiB        int
	Networks         []string
	AllowEgress      bool
	Environment      map[string]string
	BootOnceNetwork  bool
	SSHUser          string
	ImageProbes      *domain.ProbeRegistration
	ProbeOverride    *domain.ProbeOverride
	Probes           *domain.ProbeRegistration
}

func comparableMachineSpec(machine domain.Machine) comparableResolvedMachine {
	networks := make([]string, len(machine.NICs))
	for index, nic := range machine.NICs {
		networks[index] = nic.NetworkName + "|" + nic.IP
	}
	return comparableResolvedMachine{
		Image: machine.Image, BackingImageHash: machine.BackingImageHash,
		Arch: machine.Arch, MachineType: machine.MachineType, CPUModel: machine.CPUModel,
		NICModel: machine.NICModel, Firmware: machine.Firmware,
		CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, Networks: networks,
		AllowEgress: machine.AllowEgress, Environment: machine.Env,
		BootOnceNetwork: machine.BootOnceNetwork, SSHUser: machine.SSHUser,
		ImageProbes: machine.ImageProbes, ProbeOverride: machine.ProbeOverride, Probes: machine.Probes,
	}
}

func TestCreateWithoutImageUsesPlatformResources(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"create", "--name", "node"}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.Arch != "x86_64" || machine.CPUs != 2 || machine.MemoryMiB != 2048 {
		t.Fatalf("platform resources = %#v", machine)
	}
}

func TestCreateUsesHostArchitectureAndNormalizesOverride(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.HostArchitecture = "arm64"
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"create", "--name", "native"}); code != 0 {
		t.Fatalf("native create code = %d, stderr = %q", code, stderr.String())
	}
	if code := c.Run(t.Context(), []string{"create", "--name", "emulated", "--arch", "x86"}); code != 0 {
		t.Fatalf("override create code = %d, stderr = %q", code, stderr.String())
	}
	native, err := c.Store.Resolve(t.Context(), "native")
	if err != nil {
		t.Fatal(err)
	}
	emulated, err := c.Store.Resolve(t.Context(), "emulated")
	if err != nil {
		t.Fatal(err)
	}
	if native.Arch != "aarch64" || emulated.Arch != "x86_64" {
		t.Fatalf("resolved architectures = native %q, override %q", native.Arch, emulated.Arch)
	}
}

func TestRunAndStackAcceptArchitectureOverrides(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "vm.yaml")
	config := `name: isa
vms:
  declarative:
    image: test/arm
    arch: aarch64
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.HostArchitecture = "amd64"
	c.Store = state.MustNew(filepath.Join(directory, "state"))
	c.Reconciler, c.Network = nil, nil
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Backend = &fakeVMBackend{}
	publishMachineSpecImageForArch(t, c.Store, "test/arm", "aarch64", false)

	if code := c.Run(t.Context(), []string{"run", "--name", "imperative", "--arch", "aarch", "test/arm"}); code != 0 {
		t.Fatalf("imperative run code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	for _, name := range []string{"imperative", "declarative"} {
		machine, err := c.Store.Resolve(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if machine.Arch != "aarch64" {
			t.Fatalf("%s architecture = %q", name, machine.Arch)
		}
	}
}

func TestRunResourceDiagnosticRemainsRuntimeError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.AddImage(t.Context(), domain.Image{
		ID: "11111111-1111-4111-8111-111111111111", Tag: "base",
		Arch: "x86_64", CPUs: 0, MemoryMiB: 512,
	}); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"run", "--name", "node", "base"}); code != 1 {
		t.Fatalf("run code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm: machine resources are invalid\n" +
		"  machine: node\n" +
		"  resolved CPUs: 0\n" +
		"  resolved memory: 512 MiB\n" +
		"  expected: CPUs and memory greater than zero\n" +
		"  system error: invalid machine resources\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestCreateRejectsRemovedProfileOption(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"create", "--name", "router", "--profile", "test/router"}); code != 2 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm: option is not supported\n" +
		"  command: vm create\n" +
		"  received option: --profile\n" +
		"  hint: run 'vm help' for command usage\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestProfileCommandIsRemoved(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	if code := c.Run(t.Context(), []string{"profile"}); code != 2 {
		t.Fatalf("profile code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm: unknown command \"profile\"\n" +
		"  requested command: profile\n" +
		"  hint: run 'vm help' to see available commands\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestStackDriftUsesCanonicalInheritedState(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "vm.yaml")
	config := `name: canonical-drift
vms:
  node:
    image: test/node
    probes:
      readiness:
        provider: cloud-init
        success_marker: READY
        failure_marker: ERROR
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(directory, "state"))
	c.Reconciler, c.Network = nil, nil
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	backend := &fakeVMBackend{}
	c.Backend = backend
	publishMachineSpecImage(t, c.Store, "test/node", false)
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("idempotent stack up code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := c.Store.Update(t.Context(), "node", func(machine *domain.Machine) error {
		machine.CPUs++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 2 ||
		!bytes.Contains(stderr.Bytes(), []byte("stack changes require guest restart confirmation")) {
		t.Fatalf("CPU drift confirmation code/stderr = %d %q", code, stderr.String())
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "--force", "-f", configPath}); code != 0 {
		t.Fatalf("forced CPU reconciliation code/stderr = %d %q", code, stderr.String())
	}
	reconciled, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.CPUs != 1 || reconciled.MemoryMiB != 512 {
		t.Fatalf("reconciled resources = %d CPUs, %d MiB", reconciled.CPUs, reconciled.MemoryMiB)
	}
	if started := backend.startedMachines[len(backend.startedMachines)-1]; started.CPUs != 1 || started.MemoryMiB != 512 {
		t.Fatalf("restarted machine resources = %d CPUs, %d MiB", started.CPUs, started.MemoryMiB)
	}
	starts := len(backend.startedMachines)
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("post-reconciliation idempotent stack up code/stderr = %d %q", code, stderr.String())
	}
	if len(backend.startedMachines) != starts {
		t.Fatalf("idempotent stack up restarted machine: starts = %d, want %d", len(backend.startedMachines), starts)
	}
	if _, err := c.Store.Update(t.Context(), "node", func(machine *domain.Machine) error {
		machine.CPUs = 1
		machine.BackingImageHash = "sha256:stale"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 ||
		!bytes.Contains(stderr.Bytes(), []byte("changed field: image")) {
		t.Fatalf("image drift code/stderr = %d %q", code, stderr.String())
	}
}

func publishMachineSpecImage(t *testing.T, store *state.Store, tag string, bootOnce bool) domain.Image {
	return publishMachineSpecImageForArch(t, store, tag, "x86_64", bootOnce)
}

func publishMachineSpecImageForArch(t *testing.T, store *state.Store, tag, arch string, bootOnce bool) domain.Image {
	t.Helper()
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(disk, []byte("test image"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{
		ID: "11111111-1111-4111-8111-111111111111", Tag: tag,
		DiskPath: disk, Format: "qcow2", Arch: arch, CPUs: 1, MemoryMiB: 512,
		BootOnceNetwork: bootOnce, SSHUser: "image-user", CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}
