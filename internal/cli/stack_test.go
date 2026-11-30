// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

type privilegeFailingNetwork struct{}

func TestStackTeardownStatusDoesNotDependOnManifest(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	deployment := vmstack.Deployment{
		Registered:   true,
		Registration: domain.StackRegistration{Name: "lab", Source: "/missing/stack.yaml", SourceDigest: "digest"},
		Teardown:     &domain.StackTeardown{Stack: "lab"},
	}
	if got := c.stackManifestStatus(deployment); got != "deleting" {
		t.Fatalf("status=%q; want deleting", got)
	}
	if stderr.String() != "" {
		t.Fatalf("unexpected manifest warning: %s", stderr.String())
	}
}

func (privilegeFailingNetwork) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	return domain.NetworkAttachment{}, nil
}
func (privilegeFailingNetwork) Release(context.Context, domain.NetworkAttachment) error {
	return nil
}
func (privilegeFailingNetwork) Destroy(_ context.Context, network domain.Network) error {
	return &vmnetwork.HostPrivilegeError{Network: network.Name, Operation: "delete managed bridge", Capability: "CAP_SYS_ADMIN", Err: errors.New("permission denied")}
}

type contextTrackingBackend struct {
	fakeVMBackend
	startContext context.Context
}

func (b *contextTrackingBackend) Start(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	b.startContext = ctx
	return b.fakeVMBackend.Start(ctx, machine, attachment, options)
}

type contextCheckingReadyWaiter struct {
	backend *contextTrackingBackend
	waited  bool
}

func TestStackGuestRestartConfirmationListsAllMachinesOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Stdin = strings.NewReader("yes\n")
	confirmed, err := c.confirmStackGuestRestarts(t.Context(), []string{"control", "worker"})
	if err != nil || !confirmed {
		t.Fatalf("confirmation = %v, %v", confirmed, err)
	}
	want := "Stack changes will stop and restart these guests, discarding their in-memory state:\n" +
		"  control\n" +
		"  worker\n" +
		"Continue? [y/N]: "
	if stderr.String() != want {
		t.Fatalf("prompt = %q, want %q", stderr.String(), want)
	}
}

func TestStackFormatV3ManagedLinkLifecycle(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := `version: "0.3"
name: demo
networks:
  admin:
    mtu: 1500
    link:
      interface: admin0
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	defer func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	exports := &fakeExportManager{runtime: domain.ExportRuntimeAbsent}
	links := &fakeNetworkLinkManager{state: domain.NetworkLinkRuntimeAbsent}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.NetworkExports, c.NetworkLinks, c.Reconciler = store, exports, exports, links, nil
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	network, err := store.ResolveNetwork(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	link, err := store.NetworkLink(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if link.OwnerStack != "demo" || link.ExternalInterface != "admin0" || links.ensures != 1 {
		t.Fatalf("saved link = %#v, ensure calls = %d", link, links.ensures)
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "down", "-f", configPath}); code != 0 {
		t.Fatalf("stack down code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := store.ResolveNetwork(t.Context(), network.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("network after stack down error = %v", err)
	}
	if _, err := store.NetworkLink(t.Context(), network.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("link after stack down error = %v", err)
	}
	if links.removes != 1 || exports.hides != 1 {
		t.Fatalf("cleanup calls: links=%d exports=%d", links.removes, exports.hides)
	}
}

func TestStackFormatV3ManagedLinkPrivilegeFailureIsRetryable(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := "version: \"0.3\"\nname: demo\nnetworks:\n  admin:\n    link: {interface: admin0}\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	defer func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	exports := &fakeExportManager{runtime: domain.ExportRuntimeAbsent}
	permission := &vmnetwork.HostPrivilegeError{Network: "admin", Operation: "configure host network link", Err: errors.New("operation not permitted")}
	links := &fakeNetworkLinkManager{state: domain.NetworkLinkRuntimeAbsent, ensureErr: permission}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.NetworkExports, c.NetworkLinks, c.Reconciler = store, exports, exports, links, nil
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{
		"host privileges are required to manage the stack network link",
		"network: admin", "external interface: admin0", "required capability: CAP_NET_ADMIN",
		"stack up -f " + configPath,
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr lacks %q: %q", want, stderr.String())
		}
	}
	if networks, err := store.ListNetworks(t.Context()); err != nil || len(networks) != 0 {
		t.Fatalf("networks after failed stack up = %#v, %v", networks, err)
	}
	if saved, err := store.ListNetworkLinks(t.Context()); err != nil || len(saved) != 0 {
		t.Fatalf("links after failed stack up = %#v, %v", saved, err)
	}
}

func (w *contextCheckingReadyWaiter) Wait(context.Context, domain.Machine) error {
	w.waited = true
	select {
	case <-w.backend.startContext.Done():
		return errors.New("machine start context ended before readiness")
	default:
		return nil
	}
}

func TestStackUpKeepsMachineStartAliveThroughReadiness(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := `name: demo
images:
  demo/base: {build: ./base}
vms:
  node:
    image: demo/base
    wait_ready: true
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base", "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	runtime := &contextTrackingBackend{}
	ready := &contextCheckingReadyWaiter{backend: runtime}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Builder = fakeImageBuilder{image: domain.Image{DiskPath: "/base", Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024}}
	c.Disk = fakeDiskCloner{path: "/machine/disk.qcow2"}
	c.Backend = runtime
	c.Network = nil
	c.Ready = ready
	c.Reconciler = nil

	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	if !ready.waited {
		t.Fatal("stack did not wait for machine readiness")
	}
	if got, want := stderr.String(), "Waiting for vm node to be ready...\n"; got != want {
		t.Fatalf("stack readiness progress = %q, want %q", got, want)
	}
	select {
	case <-runtime.startContext.Done():
	default:
		t.Fatal("machine start context remained active after readiness")
	}
}

func TestStackBuildFormatV2BuildsEachTagOnceWithArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	for _, name := range []string{"node", "shared"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "Image.pkr.hcl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(dir, "vm.yaml")
	config := `version: "0.2"
name: demo
vms:
  node:
    image: {build: {path: ./node, args: {CIDR: 10.77.0.0/24}}}
  first:
    image: {tag: library/shared, build: {path: ./shared, args: {ROLE: worker}}}
  second:
    image: {tag: library/shared, build: {path: ./shared, args: {ROLE: worker}}}
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := &countingImageBuilder{image: domain.Image{Format: "qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Builder = builder
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"stack", "build", "-f", configPath}); code != 0 {
		t.Fatalf("stack build code = %d, stderr = %q", code, stderr.String())
	}
	if builder.count != 2 {
		t.Fatalf("build count = %d, want one build per unique tag", builder.count)
	}
	if got, want := builder.directories, []string{filepath.Join(dir, "node"), filepath.Join(dir, "shared")}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("build directories = %#v, want %#v", got, want)
	}
	if builder.variables[0]["CIDR"] != "10.77.0.0/24" || builder.variables[1]["ROLE"] != "worker" {
		t.Fatalf("build variables = %#v", builder.variables)
	}
	for _, reserved := range []string{"vm_ssh_authorized_key", "vm_ssh_private_key_file"} {
		if builder.variables[0][reserved] == "" || builder.variables[1][reserved] == "" {
			t.Fatalf("build variables lack injected %s: %#v", reserved, builder.variables)
		}
	}
	if code := c.Run(t.Context(), []string{"stack", "build", "-f", configPath}); code != 0 || builder.count != 2 {
		t.Fatalf("cached stack build code/count = %d/%d, stderr = %q", code, builder.count, stderr.String())
	}
	if code := c.Run(t.Context(), []string{"stack", "build", "--no-cache", "-f", configPath}); code != 0 || builder.count != 4 {
		t.Fatalf("no-cache stack build code/count = %d/%d, stderr = %q", code, builder.count, stderr.String())
	}
}

func TestStackUpFormatV2ReportsAllMissingImagesBeforeMutation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	buildDir := filepath.Join(dir, "build")
	if err := os.Mkdir(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "vm.yaml")
	config := `version: "0.2"
name: demo
networks:
  lab: {}
vms:
  alpha:
    image: missing/alpha
    nics: [{network: lab}]
  beta:
    image: {tag: missing/built, build: {path: ./build}}
    nics: [{network: lab}]
  gamma:
    image: missing/alpha
    nics: [{network: lab}]
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	reconciled := false
	builder := &countingImageBuilder{image: domain.Image{Format: "qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Builder = builder
	c.Reconciler = runtimeReconcilerFunc(func(context.Context) error {
		reconciled = true
		return nil
	})
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 {
		t.Fatalf("stack up code = %d, want 1", code)
	}
	for _, want := range []string{
		"stack images are unavailable",
		"missing/alpha (machines: alpha, gamma)",
		"missing/built (machines: beta)",
		"vm stack build",
		"vm stack up --build",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stack up stderr lacks %q: %q", want, stderr.String())
		}
	}
	if reconciled || builder.count != 0 {
		t.Fatalf("failed preflight reconciled = %v, build count = %d", reconciled, builder.count)
	}
	if networks, err := c.Store.ListNetworks(t.Context()); err != nil || len(networks) != 0 {
		t.Fatalf("networks after failed preflight = %#v, %v", networks, err)
	}
	if machines, err := c.Store.List(t.Context()); err != nil || len(machines) != 0 {
		t.Fatalf("machines after failed preflight = %#v, %v", machines, err)
	}

	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "--build", "-f", configPath}); code != 1 {
		t.Fatalf("stack up --build code = %d, want 1", code)
	}
	if builder.count != 0 {
		t.Fatalf("stack up --build built before reporting missing external images: %d", builder.count)
	}
}

func TestStackUpFormatV2BuildsOnlyWhenRequested(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	buildDir := filepath.Join(dir, "build")
	if err := os.Mkdir(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "vm.yaml")
	config := `version: "0.2"
name: demo
vms:
  node:
    image: {build: {path: ./build, args: {ROLE: node}}}
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := &countingImageBuilder{image: domain.Image{Format: "qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Builder = builder
	c.Disk = fakeDiskCloner{path: "/machine/disk.qcow2"}
	c.Backend = &fakeVMBackend{}
	c.Network = nil
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 || builder.count != 0 {
		t.Fatalf("plain stack up code/builds = %d/%d, stderr = %q", code, builder.count, stderr.String())
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "--build", "-f", configPath}); code != 0 {
		t.Fatalf("stack up --build code = %d, stderr = %q", code, stderr.String())
	}
	if builder.count != 1 || builder.variables[0]["ROLE"] != "node" {
		t.Fatalf("build count/variables = %d/%#v", builder.count, builder.variables)
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil || machine.Image != "demo/node" || machine.State != domain.MachineRunning {
		t.Fatalf("stack machine = %#v, %v", machine, err)
	}
}

func TestStackUpIsIdempotentAndDownRemovesOnlyOwnedResources(t *testing.T) {
	var stdout, stderr bytes.Buffer
	t.Setenv("VM_TEST_STACK_TOKEN", "secret-from-host")
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := `name: demo
images:
  demo/base: {build: ./base}
networks:
  lab: {}
  data: {mtu: 1400}
vms:
  first:
    image: demo/base
    env:
      DHCP_CIDR: {value: 10.0.0.0/8}
      DEPLOY_TOKEN:
        valueFrom:
          env: VM_TEST_STACK_TOKEN
    allow_egress: true
    publish:
      - {host_port: 8888, guest_port: 80, protocol: tcp}
    nics:
      - {network: lab, mac: "02:00:00:00:00:11"}
      - {network: data}
    wait_ready: true
  second: {image: demo/base, nics: [{network: lab}], depends_on: [first]}
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base", "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	builder := &countingImageBuilder{image: domain.Image{DiskPath: "/base", Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, BootOnceNetwork: true}}
	ready := &fakeReadyWaiter{}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Builder = builder
	c.Disk = fakeDiskCloner{path: "/machine/disk.qcow2"}
	vmBackend := &fakeVMBackend{}
	c.Backend = vmBackend
	c.Network = nil
	c.Ready = ready
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "unrelated", Name: "unrelated", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
			t.Fatalf("stack up attempt %d code = %d, stderr = %q", attempt+1, code, stderr.String())
		}
	}
	if builder.count != 1 {
		t.Fatalf("build count = %d, want 1", builder.count)
	}
	if len(ready.machines) != 2 {
		t.Fatalf("stack readiness waits = %d, want one per up", len(ready.machines))
	}
	for _, machine := range ready.machines {
		if machine.Name != "first" || !machine.BootOnceNetwork {
			t.Fatalf("stack readiness machine = %#v, want PXE metadata from built image", machine)
		}
	}
	for _, name := range []string{"first", "second"} {
		machine, err := c.Store.Resolve(t.Context(), name)
		if err != nil || machine.Stack != "demo" || machine.State != domain.MachineRunning {
			t.Fatalf("machine %s = %#v, %v", name, machine, err)
		}
		if name == "first" && (len(machine.NICs) != 2 || machine.NICs[0].MAC != "02:00:00:00:00:11" || machine.NICs[1].NetworkName != "data") {
			t.Fatalf("multi-NIC stack machine = %#v", machine.NICs)
		}
		if name == "first" && (machine.Env["DHCP_CIDR"] != "10.0.0.0/8" || machine.Env["DEPLOY_TOKEN"] != "secret-from-host" || machine.ConfigDrivePath == "") {
			t.Fatalf("guest environment = %#v, config drive = %q", machine.Env, machine.ConfigDrivePath)
		}
	}
	changedConfig := strings.Replace(config, "DHCP_CIDR: {value: 10.0.0.0/8}", "DHCP_CIDR: {value: 10.1.0.0/16}", 1)
	if err := os.WriteFile(configPath, []byte(changedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 || !strings.Contains(stderr.String(), "changed field: environment") {
		t.Fatalf("changed environment code/stderr = %d %q", code, stderr.String())
	}
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"rm", "first"}); code != 1 {
		t.Fatalf("imperative destroy of stack VM code = %d, want 1", code)
	}
	if code := c.Run(t.Context(), []string{"network", "destroy", "lab"}); code != 1 {
		t.Fatalf("imperative destroy of stack network code = %d, want 1", code)
	}
	if err := c.Store.Add(t.Context(), domain.Machine{
		ID: "retired-id", Name: "retired", Image: "demo/base", Stack: "demo", State: domain.MachineStopped,
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.AddNetwork(t.Context(), domain.Network{
		ID: "retired-network-id", Name: "retired-network", Bridge: "vmbretired", MTU: 1500, Stack: "demo",
	}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "down", "-f", configPath}); code != 0 {
		t.Fatalf("stack down code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := c.Store.Resolve(t.Context(), "unrelated"); err != nil {
		t.Fatalf("stack down removed unrelated machine: %v", err)
	}
	if _, err := c.Store.Resolve(t.Context(), "first"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("stack machine remains: %v", err)
	}
	if _, err := c.Store.Resolve(t.Context(), "retired"); err != nil {
		t.Fatalf("stack down removed orphan machine: %v", err)
	}
	if _, err := c.Store.ResolveNetwork(t.Context(), "retired-network"); err != nil {
		t.Fatalf("stack down removed orphan network: %v", err)
	}
	wantWarning := "warning: stack has retained orphan resources\n" +
		"  stack: demo\n" +
		"  source: " + configPath + "\n" +
		"  machines: retired\n" +
		"  networks: retired-network\n" +
		"  hint: rerun with '--remove-orphans' to delete them\n"
	if stderr.String() != wantWarning {
		t.Fatalf("stack down warning = %q, want %q", stderr.String(), wantWarning)
	}
	if len(vmBackend.unpublished) != 0 {
		t.Fatalf("stack down tried live unpublish after stopping QEMU: %#v", vmBackend.unpublished)
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "down", "--remove-orphans", "-f", configPath}); code != 0 {
		t.Fatalf("stack down --remove-orphans code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := c.Store.Resolve(t.Context(), "retired"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("orphan machine remains after explicit removal: %v", err)
	}
	if _, err := c.Store.ResolveNetwork(t.Context(), "retired-network"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("orphan network remains after explicit removal: %v", err)
	}
	if strings.Contains(stderr.String(), "retained orphan resources") {
		t.Fatalf("explicit orphan removal emitted retention warning: %q", stderr.String())
	}
}

func TestStackUpUsesUndeclaredNetworkWithoutOwningIt(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := `name: consumer
images:
  demo/base: {build: ./base}
networks:
  private: {}
vms:
  node:
    image: demo/base
    nics:
      - {network: shared}
      - {network: private}
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base", "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "shared-network-id", Name: "shared", Bridge: "vmbshared", MTU: 1500, Stack: "provider"}); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = store
	builder := &countingImageBuilder{image: domain.Image{DiskPath: "/base", Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024}}
	c.Builder = builder
	c.Disk = fakeDiskCloner{path: "/machine/disk.qcow2"}
	c.Backend = &fakeVMBackend{}
	c.Network = nil
	c.Reconciler = nil

	for attempt := 0; attempt < 2; attempt++ {
		if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
			t.Fatalf("stack up attempt %d code = %d, stderr = %q", attempt+1, code, stderr.String())
		}
	}
	if builder.count != 1 {
		t.Fatalf("build count = %d, want 1", builder.count)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if len(machine.NICs) != 2 || machine.NICs[0].NetworkName != "shared" || machine.NICs[1].NetworkName != "private" {
		t.Fatalf("machine NICs = %#v", machine.NICs)
	}
	shared, err := store.ResolveNetwork(t.Context(), "shared")
	if err != nil || shared.Stack != "provider" {
		t.Fatalf("shared network = %#v, %v", shared, err)
	}
	private, err := store.ResolveNetwork(t.Context(), "private")
	if err != nil || private.Stack != "consumer" {
		t.Fatalf("private network = %#v, %v", private, err)
	}

	if code := c.Run(t.Context(), []string{"stack", "down", "-f", configPath}); code != 0 {
		t.Fatalf("stack down code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := store.ResolveNetwork(t.Context(), "shared"); err != nil {
		t.Fatalf("stack down removed referenced network: %v", err)
	}
	if _, err := store.ResolveNetwork(t.Context(), "private"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("owned network remains after stack down: %v", err)
	}
}

func TestStackUpRejectsMissingUndeclaredNetworkBeforeMutation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := `name: consumer
networks:
  private: {}
vms:
  node:
    image: demo/base
    nics: [{network: missing}]
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Reconciler = nil

	if code := c.Run(t.Context(), []string{"stack", "validate", "-f", configPath}); code != 0 {
		t.Fatalf("stack validate code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 {
		t.Fatalf("stack up code = %d, want 1", code)
	}
	want := "vm: referenced network not found\n" +
		"  stack: consumer\n" +
		"  machine: node\n" +
		"  requested network: missing\n" +
		"  hint: create the network or declare it under 'networks' before running the stack\n"
	if stderr.String() != want {
		t.Fatalf("stack up error = %q, want %q", stderr.String(), want)
	}
	if networks, err := c.Store.ListNetworks(t.Context()); err != nil || len(networks) != 0 {
		t.Fatalf("networks after failed preflight = %#v, %v", networks, err)
	}
	if machines, err := c.Store.List(t.Context()); err != nil || len(machines) != 0 {
		t.Fatalf("machines after failed preflight = %#v, %v", machines, err)
	}
}

func TestStackDownReportsExactPrivilegedRetryForRetainedNamespace(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(configPath, []byte("name: demo\nnetworks:\n  provisioning: {}\nvms: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, Stack: "demo"}); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, privilegeFailingNetwork{}, nil
	if code := c.Run(t.Context(), []string{"stack", "down", "--force", "-f", configPath}); code != 1 {
		t.Fatalf("stack down code = %d, want 1", code)
	}
	for _, want := range []string{
		"host privileges are required to delete the stack network",
		"required capability: CAP_SYS_ADMIN",
		"recovery: the network record was restored",
		"sudo ",
		"--state-dir " + store.Dir(),
		"stack down --force -f " + configPath,
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr missing %q: %q", want, stderr.String())
		}
	}
	if _, err := store.ResolveNetwork(t.Context(), "provisioning"); err != nil {
		t.Fatalf("network record was not restored: %v", err)
	}
}

func TestStackRemovalPrivilegeRetryUsesRegisteredName(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(filepath.Join(t.TempDir(), "state"))
	now := time.Now().UTC()
	if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{
		Name: "demo", Source: "/missing/vm.yaml", SourceDigest: "digest", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, Stack: "demo"}); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, privilegeFailingNetwork{}, nil
	if code := c.Run(t.Context(), []string{"stack", "rm", "--force", "demo"}); code != 1 {
		t.Fatalf("stack rm code = %d, want 1", code)
	}
	for _, want := range []string{
		"host privileges are required to delete the stack network",
		"stack down --force demo",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr missing %q: %q", want, stderr.String())
		}
	}
	if strings.Contains(stderr.String(), "/missing/vm.yaml") {
		t.Fatalf("registered stack retry depends on missing manifest: %q", stderr.String())
	}
	if _, err := store.StackRegistration(t.Context(), "demo"); err != nil {
		t.Fatalf("failed stack rm removed registration: %v", err)
	}
}

func TestStackDownReportsNetworkPairDependency(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(configPath, []byte("name: demo\nnetworks:\n  fabric: {}\nvms: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	now := time.Now().UTC()
	network := domain.Network{ID: "bb000000-0000-4000-8000-000000000001", Name: "fabric", Bridge: "vmbbb000000", MTU: 1300, Stack: "demo", CreatedAt: now}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000002", ProtocolVersion: 2, LocalNetworkID: network.ID, Role: domain.PairOfferer,
		PrivateKeyPath: "/secret", PublicKey: "public", RemotePublicKey: "remote",
		LocalAddress: "fd00::/127", RemoteAddress: "fd00::1/127", ListenPort: 51820,
		RemoteEndpoint: "192.0.2.2:51820", WireGuardMTU: 1380, InterfaceName: "vmppair",
		ExchangeState: domain.PairConfigured, ApplyState: domain.PairApplied, OfferDigest: "digest",
		Segments:  []domain.PairSegment{{NetworkID: network.ID, NetworkName: "fabric", SegmentID: "bb000000-0000-4000-8000-000000000002", VNI: 7700, Port: 4789, MTU: 1300}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Reconciler = store, nil
	if code := c.Run(t.Context(), []string{"stack", "down", "-f", configPath}); code != 1 {
		t.Fatalf("stack down code = %d, want 1", code)
	}
	for _, want := range []string{
		"network cannot be deleted while it belongs to a pair",
		"network: fabric",
		"--state-dir \"" + store.Dir() + "\"",
		"network pair remove " + pair.ID,
		"first, then retry deletion",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr missing %q: %q", want, stderr.String())
		}
	}
}

func TestStackUpResolvesEnvironmentBeforeMutation(t *testing.T) {
	const source = "VM_TEST_STACK_MISSING_INPUT"
	if err := os.Unsetenv(source); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := `name: missing-input
networks:
  lab: {}
vms:
  tower:
    image: demo/tower
    nics: [{network: lab}]
    env:
      DEPLOY_TOKEN:
        valueFrom:
          env: VM_TEST_STACK_MISSING_INPUT
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"stack", "validate", "-f", configPath}); code != 0 {
		t.Fatalf("validate code = %d, stderr = %q", code, stderr.String())
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 1 ||
		!strings.Contains(stderr.String(), "required environment variable is not set") ||
		!strings.Contains(stderr.String(), "expected host variable: VM_TEST_STACK_MISSING_INPUT") {
		t.Fatalf("stack up code/stderr = %d %q", code, stderr.String())
	}
	if networks, err := c.Store.ListNetworks(t.Context()); err != nil || len(networks) != 0 {
		t.Fatalf("networks after missing input = %#v, %v", networks, err)
	}
	if machines, err := c.Store.List(t.Context()); err != nil || len(machines) != 0 {
		t.Fatalf("machines after missing input = %#v, %v", machines, err)
	}
}

func TestStackValidateDoesNotReconcileRuntimeState(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(configPath, []byte("name: demo\nvms:\n  node: {image: demo/base}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reconciled := false
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = runtimeReconcilerFunc(func(context.Context) error {
		reconciled = true
		return nil
	})
	if code := c.Run(t.Context(), []string{"stack", "validate", "-f", configPath}); code != 0 {
		t.Fatalf("validate code = %d, stderr = %q", code, stderr.String())
	}
	if reconciled {
		t.Fatal("stack validate reconciled runtime state")
	}
}

func TestStackCatalogAndRemovalDoNotRequireManifest(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	config := "name: demo\nnetworks:\n  lab: {}\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	c := newTestCLI(&stdout, &stderr)
	c.Store = store
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	registration, err := store.StackRegistration(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if registration.Source != configPath || registration.SourceDigest != vmstack.ManifestDigest([]byte(config)) {
		t.Fatalf("stack registration = %#v", registration)
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "list"}); code != 0 {
		t.Fatalf("stack list code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"NAME", "MANIFEST", "demo", configPath, "current", "1"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stack list output lacks %q: %q", want, stdout.String())
		}
	}

	if err := os.WriteFile(configPath, []byte(config+"# changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"stack", "list"}); code != 0 || !strings.Contains(stdout.String(), "changed") {
		t.Fatalf("changed stack list code/output = %d, %q", code, stdout.String())
	}
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "inspect", "demo"}); code != 0 {
		t.Fatalf("stack inspect code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"NAME", "demo", "MANIFEST", configPath, "STATUS", "missing", "NETWORKS", "lab"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stack inspect output lacks %q: %q", want, stdout.String())
		}
	}
	for _, want := range []string{"warning: recorded stack manifest is missing", "stack: demo", "recorded path: " + configPath, "vm stack rm \"demo\""} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stack inspect warning lacks %q: %q", want, stderr.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "rm", "demo"}); code != 0 {
		t.Fatalf("stack rm code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := store.ResolveNetwork(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("stack network after stack rm error = %v", err)
	}
	if _, err := store.StackRegistration(t.Context(), "demo"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("stack registration after stack rm error = %v", err)
	}
}

func TestStackListDiscoversLegacyOwnedResources(t *testing.T) {
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	var stdout, stderr bytes.Buffer
	store := state.MustNew(filepath.Join(t.TempDir(), "state"))
	if err := store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", Stack: "legacy", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = store
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"stack", "list"}); code != 0 {
		t.Fatalf("stack list code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"legacy", "unregistered"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("legacy stack list output lacks %q: %q", want, stdout.String())
		}
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"stack", "down", "legacy"}); code != 0 {
		t.Fatalf("legacy stack down code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := store.Resolve(t.Context(), "node"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("legacy stack machine after down error = %v", err)
	}
}

func TestStackSavedCommandsCompleteStackNames(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(filepath.Join(t.TempDir(), "state"))
	if err := store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", Stack: "demo", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = store
	c.Reconciler = nil
	for _, command := range []string{"inspect", "down", "rm"} {
		stdout.Reset()
		stderr.Reset()
		if code := c.complete(t.Context(), []string{"stack", command, "de"}); code != 0 {
			t.Fatalf("stack %s completion code = %d, stderr = %q", command, code, stderr.String())
		}
		if stdout.String() != "demo\n" {
			t.Fatalf("stack %s completion = %q", command, stdout.String())
		}
	}
}

func TestStackListAliasAndUnknownCommandValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(configPath, []byte("name: demo\nvms:\n  node: {image: demo/base}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", Image: "demo/base", Stack: "demo", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"stack", "ps", "-f", configPath}); code != 0 {
		t.Fatalf("stack ls code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "NAME") || !strings.Contains(stdout.String(), "node") {
		t.Fatalf("stack ls output = %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	missing := filepath.Join(dir, "missing.yaml")
	if code := c.Run(t.Context(), []string{"stack", "frobnicate", "-f", missing}); code != 2 {
		t.Fatalf("unknown stack command code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm: unknown stack command \"frobnicate\"\n" +
		"  expected: validate, config, build, push, pull, up, list, inspect, identity, ps, freeze, snapshot, restore, stop, down, or rm\n" +
		"  hint: run 'vm help'\n"
	if stderr.String() != want {
		t.Fatalf("unknown stack command error = %q, want %q", stderr.String(), want)
	}
	if strings.Contains(stderr.String(), missing) {
		t.Fatalf("unknown command tried to load stack file: %q", stderr.String())
	}
}

func TestStackIdentityPrintsPathAndPublicKey(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(configPath, []byte("name: demo\nnetworks:\n  lab: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(filepath.Join(dir, "state"))
	c := newTestCLI(&stdout, &stderr)
	c.Store = store
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", configPath}); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	registration, err := store.StackRegistration(t.Context(), "demo")
	if err != nil || registration.SSHKeyID == "" {
		t.Fatalf("stack registration = %#v, %v", registration, err)
	}
	key, err := store.Key(t.Context(), registration.SSHKeyID)
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(store.Dir(), "ssh", "keys", key.ID, "identity")

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "identity", "demo", "--path"}); code != 0 || stdout.String() != wantPath+"\n" {
		t.Fatalf("stack identity --path code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if info, err := os.Stat(wantPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("materialized private key: %v", err)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"stack", "identity", "demo", "--public"}); code != 0 || stdout.String() != public {
		t.Fatalf("stack identity --public code = %d, stdout = %q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"stack", "identity", "demo"}); code != 0 {
		t.Fatalf("stack identity code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"STACK", "demo", "IDENTITY FILE", wantPath, "PUBLIC KEY", strings.TrimSpace(public)} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stack identity output lacks %q: %q", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "BEGIN OPENSSH") {
		t.Fatalf("stack identity printed key material: %q", stdout.String())
	}

	for _, args := range [][]string{
		{"stack", "identity", "demo", "--path", "--public"},
		{"stack", "identity"},
		{"stack", "identity", "demo", "extra"},
		{"stack", "identity", "-f", configPath, "demo"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := c.Run(t.Context(), args); code == 0 {
			t.Fatalf("%q succeeded: %q", args, stdout.String())
		}
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "identity", "missing"}); code == 0 || !strings.Contains(stderr.String(), "stack is not registered") {
		t.Fatalf("unknown stack code = %d, stderr = %q", code, stderr.String())
	}
}
