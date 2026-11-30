// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	wgdry "github.com/NVIDIA/vmctl/internal/clients/wireguard/dryrun"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func dryServices(store *state.Store) (RuntimeServices, *ipdry.Client) {
	client := ipdry.New()
	return NewRuntimeServicesWithClients(store, client, wgdry.New()), client
}

type coordinatedNamespaceClient struct {
	toolip.Client
	mu           sync.Mutex
	releaseStart chan struct{}
	bothStarted  chan struct{}
	started      []int
	stopped      []int
}

func newCoordinatedNamespaceClient(client toolip.Client) *coordinatedNamespaceClient {
	return &coordinatedNamespaceClient{
		Client:       client,
		releaseStart: make(chan struct{}),
		bothStarted:  make(chan struct{}),
	}
}

func (c *coordinatedNamespaceClient) StartNamespace(ctx context.Context, owner string) (int, error) {
	pid, err := c.Client.StartNamespace(ctx, owner)
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.started = append(c.started, pid)
	if len(c.started) == 2 {
		close(c.bothStarted)
	}
	c.mu.Unlock()
	select {
	case <-c.releaseStart:
		return pid, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (c *coordinatedNamespaceClient) StopNamespace(ctx context.Context, pid int) error {
	err := c.Client.StopNamespace(ctx, pid)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.stopped = append(c.stopped, pid)
	}
	return err
}

func (c *coordinatedNamespaceClient) snapshot() (started, stopped []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.started...), append([]int(nil), c.stopped...)
}

func TestMACForIDIsStableAndLocallyAdministered(t *testing.T) {
	a := MACForID("aaaaaaaa-0000-4000-8000-000000000000")
	b := MACForID("aaaaaaaa-0000-4000-8000-000000000000")
	c := MACForID("bbbbbbbb-0000-4000-8000-000000000000")
	if a != b || a == c {
		t.Fatalf("MACs are not stable and distinct: %q %q %q", a, b, c)
	}
	parsed, err := net.ParseMAC(a)
	if err != nil || parsed[0]&0x03 != 0x02 {
		t.Fatalf("MAC is not locally administered unicast: %q", a)
	}
}

func TestNamespaceStartPolicyErrorPointsToVMHostSetup(t *testing.T) {
	cause := errors.New("user namespace denied")
	err := namespaceStartError(&toolip.StartError{Executable: "unshare", Policy: true, Cause: cause})
	want := "rootless network namespace could not start\n" +
		"  executable: unshare\n" +
		"  reason: blocked by host security policy\n" +
		"  hint: run 'sudo vm host setup --apply --development --skip-deps' to authorize the vm executable"
	if err == nil || err.Error() != want {
		t.Fatalf("namespace start error = %q, want %q", err, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("namespace start error = %v, want original cause", err)
	}
}

func TestAllowEgressUsesHostRoutedBackend(t *testing.T) {
	services, _ := dryServices(state.MustNew(t.TempDir()))
	manager := services.Attachments
	attachment, err := manager.Prepare(t.Context(), domain.Machine{
		ID: "abcdef00-0000-4000-8000-000000000000", NICs: []domain.MachineNIC{{NetworkName: "default"}}, AllowEgress: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTapFiles(t, attachment)
	if !attachment.AllowEgress {
		t.Fatalf("missing host-routed egress marker: %#v", attachment)
	}
}

func TestPrepareCreatesPureL2BridgeAndTap(t *testing.T) {
	services, client := dryServices(state.MustNew(t.TempDir()))
	manager := services.Attachments
	attachment, err := manager.Prepare(t.Context(), domain.Machine{ID: "abcdef00-0000-4000-8000-000000000000", NICs: []domain.MachineNIC{{NetworkName: "default"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTapFiles(t, attachment)
	if len(attachment.NICs) != 1 || len(attachment.NICs[0].Tap) > 15 || len(attachment.NICs[0].Bridge) > 15 {
		t.Fatalf("interface names exceed Linux limit: %#v", attachment)
	}
	namespace := client.Namespaces()[attachment.NICs[0].NamespacePID]
	bridge, bridgeExists := namespace.Bridges[attachment.NICs[0].Bridge]
	tap, tapExists := namespace.Taps[attachment.NICs[0].Tap]
	if !bridgeExists || bridge.MTU != 1500 || !tapExists || tap.Bridge != bridge.Name || tap.MTU != 1500 {
		t.Fatalf("pure L2 state = namespace %#v, bridge %#v, tap %#v", namespace, bridge, tap)
	}
}

func TestDestroyReportsNamespacePrivilegeRequirement(t *testing.T) {
	store := state.MustNew(t.TempDir())
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddNamespace(4242, "network-id")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationDeleteBridge, Err: errors.New("nsenter: permission denied")})
	err := manager.Destroy(t.Context(), domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", NamespacePID: 4242})
	var privilege *HostPrivilegeError
	if !errors.As(err, &privilege) || privilege.RequiredCapability() != "CAP_SYS_ADMIN" {
		t.Fatalf("Destroy error = %v, want CAP_SYS_ADMIN HostPrivilegeError", err)
	}
}

func TestDestroyRecognizesPermissionFailureInCapturedCommandOutput(t *testing.T) {
	services, client := dryServices(state.MustNew(t.TempDir()))
	manager := services.Attachments
	client.AddNamespace(4242, "network-id")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationDeleteBridge, Err: &capturedCommandError{
		err: errors.New("exit status 1"), output: "nsenter: cannot open /proc/4242/ns/user: Permission denied\n",
	}})
	err := manager.Destroy(t.Context(), domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", NamespacePID: 4242})
	var privilege *HostPrivilegeError
	if !errors.As(err, &privilege) || privilege.RequiredCapability() != "CAP_SYS_ADMIN" {
		t.Fatalf("Destroy error = %v, want captured-output CAP_SYS_ADMIN HostPrivilegeError", err)
	}
}

func TestDestroyReportsNamespaceStopFailure(t *testing.T) {
	services, client := dryServices(state.MustNew(t.TempDir()))
	manager := services.Attachments
	client.AddNamespace(4242, "network-id")
	stopErr := errors.New("stop failed")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationStopNamespace, Err: stopErr})

	err := manager.Destroy(t.Context(), domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", NamespacePID: 4242})
	if !errors.Is(err, stopErr) {
		t.Fatalf("Destroy error = %v, want namespace stop failure", err)
	}
	want := "network runtime cleanup failed\n" +
		"  network: provisioning\n" +
		"  stage: stop network namespace\n" +
		"  hint: inspect the network namespace before retrying"
	if got := err.Error(); got != want {
		t.Fatalf("Destroy error = %q, want %q", got, want)
	}
}

func TestStopOwnedNamespaceDoesNotSignalUnownedProcess(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	client.AddNamespace(4242, "another-network")

	stopped, err := services.Attachments.stopOwnedNamespace(t.Context(), 4242, network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped {
		t.Fatal("unowned process was reported stopped")
	}
	if countActions(client.Actions(), toolip.OperationStopNamespace) != 0 {
		t.Fatalf("actions = %#v, want no stop", client.Actions())
	}
	if !client.Namespaces()[4242].Alive {
		t.Fatal("unowned process was signaled")
	}
}

func TestDestroyDoesNotSignalReusedNamespacePID(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{
		ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", NamespacePID: 4242,
		NamespaceProcessStartTime: 1, NamespaceHostBootID: "older-host-boot",
	}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	client.AddNamespace(4242, network.ID)

	err := services.Attachments.Destroy(t.Context(), network)
	var conflict *diagnostic.Error
	if !errors.As(err, &conflict) || conflict.Code != diagnostic.CodeConflict {
		t.Fatalf("Destroy error = %v, want process identity conflict", err)
	}
	if countActions(client.Actions(), toolip.OperationStopNamespace) != 0 {
		t.Fatalf("actions = %#v, want no stop", client.Actions())
	}
	if !client.Namespaces()[4242].Alive {
		t.Fatal("reused process was signaled")
	}
}

type capturedCommandError struct {
	err    error
	output string
}

func (e *capturedCommandError) Error() string       { return e.err.Error() }
func (e *capturedCommandError) Unwrap() error       { return e.err }
func (e *capturedCommandError) DebugOutput() string { return e.output }

func TestPrepareCreatesOneTapPerOrderedNIC(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, network := range []domain.Network{
		{ID: "admin-id", Name: "admin", Bridge: "vmbadmin", MTU: 1500},
		{ID: "data-id", Name: "data", Bridge: "vmbdata", MTU: 1400},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	services, client := dryServices(store)
	manager := services.Attachments
	attachment, err := manager.Prepare(t.Context(), domain.Machine{
		ID: "abcdef00-0000-4000-8000-000000000000", NICs: []domain.MachineNIC{{NetworkName: "admin"}, {NetworkName: "data"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTapFiles(t, attachment)
	if len(attachment.NICs) != 2 || attachment.NICs[0].Tap == attachment.NICs[1].Tap || attachment.NICs[0].NamespacePID == attachment.NICs[1].NamespacePID {
		t.Fatalf("attachments = %#v", attachment.NICs)
	}
	namespaces := client.Namespaces()
	if namespaces[attachment.NICs[0].NamespacePID].Owner != "admin-id" || namespaces[attachment.NICs[1].NamespacePID].Owner != "data-id" {
		t.Fatalf("namespaces = %#v", namespaces)
	}
}

func TestConcurrentNamespaceCreationKeepsOneCanonicalAnchor(t *testing.T) {
	directory := t.TempDir()
	setupStore := state.MustNew(directory)
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500}
	if err := setupStore.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}

	client := newCoordinatedNamespaceClient(ipdry.New())
	runtimes := []*namespaceRuntime{
		{Store: state.MustNew(directory), IP: client},
		{Store: state.MustNew(directory), IP: client},
	}
	type result struct {
		anchor int
		holder int
		err    error
	}
	results := make(chan result, len(runtimes))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, runtime := range runtimes {
		go func() {
			anchor, holder, err := runtime.networkNamespace(ctx, network)
			results <- result{anchor: anchor, holder: holder, err: err}
		}()
	}

	select {
	case <-client.bothStarted:
		close(client.releaseStart)
	case <-ctx.Done():
		close(client.releaseStart)
		t.Fatal("concurrent namespace creators did not overlap")
	}

	got := []result{<-results, <-results}
	for _, result := range got {
		if result.err != nil {
			t.Fatal(result.err)
		}
	}
	if got[0].anchor != got[1].anchor {
		t.Fatalf("concurrent callers selected different namespace anchors: %#v", got)
	}
	holders := 0
	for _, result := range got {
		if result.holder != 0 {
			holders++
			if result.holder != result.anchor {
				t.Fatalf("winning namespace holder does not match canonical anchor: %#v", got)
			}
		}
	}
	if holders != 1 {
		t.Fatalf("namespace holders = %#v, want exactly one winning creator", got)
	}
	stored, err := setupStore.ResolveNetwork(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NamespacePID != got[0].anchor {
		t.Fatalf("saved namespace PID = %d, canonical anchor = %d", stored.NamespacePID, got[0].anchor)
	}
	started, stopped := client.snapshot()
	if len(started) != 2 || len(stopped) != 1 || stopped[0] == stored.NamespacePID {
		t.Fatalf("namespace processes started=%#v stopped=%#v canonical=%d", started, stopped, stored.NamespacePID)
	}
}

func TestPrepareRejectsRunningLegacySharedNamespace(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "running-machine", Name: "running", State: domain.MachineRunning,
		Runtime: &domain.Runtime{NamespacePID: 111, NICs: []domain.RuntimeNIC{{NetworkID: network.ID, Tap: "vmtlegacy"}}},
	}); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddProcess(111)
	_, err := manager.Prepare(t.Context(), domain.Machine{ID: "new-machine", NICs: []domain.MachineNIC{{NetworkName: network.Name}}})
	if err == nil || !strings.Contains(err.Error(), "network runtime requires namespace migration") || !strings.Contains(err.Error(), "running") {
		t.Fatalf("Prepare error = %v, want legacy migration guidance", err)
	}
	if len(client.Namespaces()) != 1 {
		t.Fatalf("started namespace despite legacy consumer: %#v", client.Namespaces())
	}
}

func TestReleaseIsIdempotentWhenNamespaceDisappears(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{
		ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242,
		NamespaceProcessStartTime: 4242, NamespaceHostBootID: "dry-run-host-boot",
	}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "qemu.pid")
	if err := os.WriteFile(pidFile, []byte("4242\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "abcdef00-0000-4000-8000-000000000000", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{PIDFile: pidFile, NICs: []domain.RuntimeNIC{{NetworkID: network.ID, Tap: "vmttest", NamespacePID: 4242}}, NamespacePID: 4242},
	}); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddNamespace(4242, network.ID)
	client.AddFault(ipdry.Fault{Operation: toolip.OperationDeleteTap, Err: syscall.EINVAL})
	if err := manager.Release(t.Context(), domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: network.ID, Tap: "vmttest", NamespacePID: 4242}}}); err != nil {
		t.Fatalf("Release returned an error after namespace teardown: %v", err)
	}
	if countActions(client.Actions(), toolip.OperationDeleteTap) != 1 {
		t.Fatalf("actions = %#v", client.Actions())
	}
}

func TestReleaseReportsTapCleanupFailureWhenSharedNamespaceMustRemain(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "retained-machine", Name: "retained", State: domain.MachineRunning,
		Runtime: &domain.Runtime{NICs: []domain.RuntimeNIC{{NetworkID: network.ID, Tap: "vmtretained", NamespacePID: 4242}}},
	}); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddNamespace(4242, network.ID)
	for _, tap := range []string{"vmttarget", "vmtretained"} {
		if err := client.EnsureTap(t.Context(), 4242, toolip.Tap{Name: tap, Bridge: network.Bridge, MTU: network.MTU}); err != nil {
			t.Fatal(err)
		}
	}
	cleanupErr := errors.New("delete shared TAP")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationDeleteTap, Err: cleanupErr})
	attachment := domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: network.ID, Tap: "vmttarget", NamespacePID: 4242}}}

	err := manager.Release(t.Context(), attachment)
	if !errors.Is(err, cleanupErr) {
		t.Fatalf("Release error = %v, want TAP cleanup failure", err)
	}
	want := "machine network cleanup failed\n" +
		"  failed operations:\n" +
		"    delete TAP interface \"vmttarget\" in namespace 4242 for network ID \"network-id\"\n" +
		"  hint: inspect the machine network namespace before retrying"
	if err.Error() != want {
		t.Fatalf("Release error = %q, want %q", err, want)
	}
	if _, exists := client.Namespaces()[4242].Taps["vmttarget"]; !exists {
		t.Fatal("failed TAP cleanup did not preserve the ambiguous interface")
	}

	if err := manager.Release(t.Context(), attachment); err != nil {
		t.Fatalf("Release retry = %v", err)
	}
	if _, exists := client.Namespaces()[4242].Taps["vmttarget"]; exists {
		t.Fatal("Release retry did not remove the target TAP")
	}
	if !client.Namespaces()[4242].Alive {
		t.Fatal("Release retry stopped a shared network namespace")
	}
}

func TestReleaseRetainsAllCleanupFailuresAndConvergesOnRetry(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddNamespace(4242, network.ID)
	if err := client.EnsureTap(t.Context(), 4242, toolip.Tap{Name: "vmttarget", Bridge: network.Bridge, MTU: network.MTU}); err != nil {
		t.Fatal(err)
	}
	deleteErr := errors.New("delete TAP")
	stopErr := errors.New("stop namespace")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationDeleteTap, Err: deleteErr})
	client.AddFault(ipdry.Fault{Operation: toolip.OperationStopNamespace, Err: stopErr})
	attachment := domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: network.ID, Tap: "vmttarget", NamespacePID: 4242}}}

	err := manager.Release(t.Context(), attachment)
	if !errors.Is(err, deleteErr) || !errors.Is(err, stopErr) {
		t.Fatalf("Release error = %v, want TAP and namespace cleanup failures", err)
	}
	want := "machine network cleanup failed\n" +
		"  failed operations:\n" +
		"    delete TAP interface \"vmttarget\" in namespace 4242 for network ID \"network-id\"\n" +
		"    stop namespace 4242 for network ID \"network-id\"\n" +
		"  hint: inspect the machine network namespace before retrying"
	if err.Error() != want {
		t.Fatalf("Release error = %q, want %q", err, want)
	}
	if saved, resolveErr := store.ResolveNetwork(t.Context(), network.ID); resolveErr != nil || saved.NamespacePID != 4242 {
		t.Fatalf("saved network after cleanup failures = %#v, %v", saved, resolveErr)
	}
	if namespace := client.Namespaces()[4242]; !namespace.Alive || len(namespace.Taps) != 1 {
		t.Fatalf("dry namespace after cleanup failures = %#v", namespace)
	}

	if err := manager.Release(t.Context(), attachment); err != nil {
		t.Fatalf("Release retry = %v", err)
	}
	if saved, resolveErr := store.ResolveNetwork(t.Context(), network.ID); resolveErr != nil || saved.NamespacePID != 0 {
		t.Fatalf("saved network after retry = %#v, %v", saved, resolveErr)
	}
	if client.Namespaces()[4242].Alive {
		t.Fatalf("dry namespace remained alive after retry: %#v", client.Namespaces()[4242])
	}
}

func TestCleanupPreparedReportsTapDescriptorCloseFailure(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "tap-descriptor-")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	services, _ := dryServices(state.MustNew(t.TempDir()))
	err = services.Attachments.cleanupPrepared(t.Context(), []domain.NICAttachment{{NetworkID: "network-id", Tap: "vmttarget", TapFile: file}})
	if err == nil {
		t.Fatal("cleanupPrepared() error = nil")
	}
	want := "machine network cleanup failed\n" +
		"  failed operations:\n" +
		"    close TAP descriptor for interface \"vmttarget\" and network ID \"network-id\"\n" +
		"  hint: inspect the machine network namespace before retrying"
	if got := err.Error(); got != want {
		t.Fatalf("cleanupPrepared() error = %q, want %q", got, want)
	}
}

func TestPrepareRetainsPrimaryAndMultipleCleanupFailures(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, network := range []domain.Network{
		{ID: "admin-id", Name: "admin", Bridge: "vmbadmin", MTU: 1500},
		{ID: "data-id", Name: "data", Bridge: "vmbdata", MTU: 1500},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	services, client := dryServices(store)
	manager := services.Attachments
	primaryErr := errors.New("prepare data TAP")
	deleteErr := errors.New("delete admin TAP")
	stopErr := errors.New("stop admin namespace")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationEnsureTap, Occurrence: 2, Err: primaryErr})
	client.AddFault(ipdry.Fault{Operation: toolip.OperationDeleteTap, Occurrence: 1, Err: deleteErr})
	client.AddFault(ipdry.Fault{Operation: toolip.OperationStopNamespace, Occurrence: 1, Err: stopErr})
	machine := domain.Machine{
		ID: "abcdef00-0000-4000-8000-000000000000", Name: "node",
		NICs: []domain.MachineNIC{{NetworkName: "admin"}, {NetworkName: "data"}},
	}

	_, err := manager.Prepare(t.Context(), machine)
	if !errors.Is(err, primaryErr) || !errors.Is(err, deleteErr) || !errors.Is(err, stopErr) {
		t.Fatalf("Prepare error = %v, want primary and both cleanup failures", err)
	}
	want := "machine network preparation failed and cleanup was incomplete\n" +
		"  machine: node\n" +
		"  recovery: network namespace or TAP state was preserved for inspection\n" +
		"  hint: inspect saved machine state and its network namespaces before retrying"
	if err.Error() != want {
		t.Fatalf("Prepare error = %q, want %q", err, want)
	}
	admin, adminErr := store.ResolveNetwork(t.Context(), "admin")
	data, dataErr := store.ResolveNetwork(t.Context(), "data")
	if adminErr != nil || admin.NamespacePID != 4242 || dataErr != nil || data.NamespacePID != 0 {
		t.Fatalf("saved networks after cleanup failure: admin=%#v, %v data=%#v, %v", admin, adminErr, data, dataErr)
	}
	if !client.Namespaces()[4242].Alive || client.Namespaces()[4243].Alive {
		t.Fatalf("dry namespaces after cleanup failure = %#v", client.Namespaces())
	}

	attachment, err := manager.Prepare(t.Context(), machine)
	if err != nil {
		t.Fatalf("Prepare retry = %v", err)
	}
	defer closeTapFiles(t, attachment)
	if len(attachment.NICs) != 2 {
		t.Fatalf("Prepare retry attachment = %#v", attachment)
	}
}

func TestReleaseStopsOnlyTheUnusedNetworkNamespace(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, network := range []domain.Network{
		{ID: "admin-id", Name: "admin", Bridge: "vmbadmin", MTU: 1500, NamespacePID: 4242},
		{ID: "data-id", Name: "data", Bridge: "vmbdata", MTU: 1500, NamespacePID: 4343},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "data-machine", Name: "data-node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{NICs: []domain.RuntimeNIC{{NetworkID: "data-id", Tap: "vmtdata", NamespacePID: 4343}}},
	}); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddNamespace(4242, "admin-id")
	client.AddNamespace(4343, "data-id")
	if err := manager.Release(t.Context(), domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: "admin-id", Tap: "vmtadmin", NamespacePID: 4242}}}); err != nil {
		t.Fatal(err)
	}
	if client.Namespaces()[4242].Alive || !client.Namespaces()[4343].Alive {
		t.Fatalf("namespaces after release = %#v", client.Namespaces())
	}
}

func TestReleaseDoesNotEnterOrStopReusedNamespacePID(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Attachments
	client.AddNamespace(4242, "foreign-owner")
	if err := manager.Release(t.Context(), domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: network.ID, Tap: "vmttest", NamespacePID: 4242}}}); err != nil {
		t.Fatal(err)
	}
	if !client.Namespaces()[4242].Alive || countActions(client.Actions(), toolip.OperationDeleteTap) != 0 {
		t.Fatalf("foreign PID was mutated: actions=%#v namespaces=%#v", client.Actions(), client.Namespaces())
	}
	got, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || got.NamespacePID != 0 {
		t.Fatalf("stale network PID was not cleared: %#v, %v", got, err)
	}
}

func TestNewExportHasStableLinuxIdentity(t *testing.T) {
	network := domain.Network{ID: "network-id", MTU: 9000}
	now := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)
	first := NewExport(network, "aaaaaaaa-0000-4000-8000-000000000000", now)
	second := NewExport(network, "aaaaaaaa-0000-4000-8000-000000000000", now)
	if first != second {
		t.Fatalf("NewExport identity is unstable: %#v %#v", first, second)
	}
	if len(first.HostInterface) > 15 || len(first.NetworkInterface) > 15 {
		t.Fatalf("export interface names exceed Linux limit: %#v", first)
	}
	mac, err := net.ParseMAC(first.HostMAC)
	if err != nil || mac[0]&0x03 != 0x02 {
		t.Fatalf("export MAC is not locally administered unicast: %q", first.HostMAC)
	}
}

func TestPublishCreatesHostVethAndAttachesPeerLive(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Exports
	client.AddNamespace(4242, network.ID)
	if err := client.EnsureBridge(t.Context(), 4242, toolip.Bridge{Name: network.Bridge, MTU: network.MTU}); err != nil {
		t.Fatal(err)
	}
	export := NewExport(network, "aaaaaaaa-0000-4000-8000-000000000000", time.Now())
	if err := manager.Publish(t.Context(), network, export); err != nil {
		t.Fatal(err)
	}
	observed, err := manager.Observe(t.Context(), network, export)
	if err != nil || observed != domain.ExportRuntimePresent {
		t.Fatalf("Observe = %q, %v", observed, err)
	}
	if countActions(client.Actions(), toolip.OperationPublishExport) != 1 {
		t.Fatalf("actions = %#v", client.Actions())
	}
}

func TestPublishEmptyNetworkStartsItsIsolatedBridge(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "isolated", Bridge: "vmbnetwork", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Exports
	export := NewExport(network, "export-id", time.Now())
	if err := manager.Publish(t.Context(), network, export); err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	if actionIndex(actions, toolip.OperationEnsureBridge) < 0 || actionIndex(actions, toolip.OperationEnsureBridge) > actionIndex(actions, toolip.OperationPublishExport) {
		t.Fatalf("bridge was not realized before export: %#v", actions)
	}
}

func TestPublishReportsHostNetworkPrivilegeAndRollsBack(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Exports
	client.AddNamespace(4242, network.ID)
	if err := client.EnsureBridge(t.Context(), 4242, toolip.Bridge{Name: network.Bridge, MTU: network.MTU}); err != nil {
		t.Fatal(err)
	}
	client.AddFault(ipdry.Fault{Operation: toolip.OperationPublishExport, Err: syscall.EPERM})
	err := manager.Publish(t.Context(), network, NewExport(network, "export-id", time.Now()))
	var privilege *HostPrivilegeError
	if !errors.As(err, &privilege) || privilege.Operation != "publish host veth" {
		t.Fatalf("Publish error = %T %v, want host privilege error", err, err)
	}
}

func TestObserveRecognizesPeerMovedToConsumer(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	manager := services.Exports
	client.AddNamespace(4242, network.ID)
	if err := client.EnsureBridge(t.Context(), 4242, toolip.Bridge{Name: network.Bridge, MTU: network.MTU}); err != nil {
		t.Fatal(err)
	}
	export := NewExport(network, "export-id", time.Now())
	if err := client.PublishExport(t.Context(), 4242, ipExport(network, export)); err != nil {
		t.Fatal(err)
	}
	client.AttachExport(export.HostInterface)
	observed, err := manager.Observe(t.Context(), network, export)
	if err != nil || observed != domain.ExportRuntimeAttached {
		t.Fatalf("Observe = %q, %v, want attached", observed, err)
	}
}

func closeTapFiles(t *testing.T, attachment domain.NetworkAttachment) {
	t.Helper()
	for _, nic := range attachment.NICs {
		if nic.TapFile != nil {
			if err := nic.TapFile.Close(); err != nil {
				t.Error(err)
			}
		}
	}
}

func countActions(actions []toolip.Action, operation toolip.Operation) int {
	count := 0
	for _, action := range actions {
		if action.Operation == operation {
			count++
		}
	}
	return count
}

func actionIndex(actions []toolip.Action, operation toolip.Operation) int {
	for index, action := range actions {
		if action.Operation == operation {
			return index
		}
	}
	return -1
}

func TestNetworkPreparationErrorShowsCause(t *testing.T) {
	cause := errors.New("inspect network namespace owner: permission denied")
	err := networkPreparationError(domain.Machine{Name: "tor"}, "create or recover isolated network namespace", "uplink-10", "", cause)
	want := "machine network preparation failed\n  machine: tor\n  network: uplink-10\n  stage: create or recover isolated network namespace\n  system error: inspect network namespace owner: permission denied"
	if err.Error() != want {
		t.Fatalf("diagnostic = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("diagnostic lost its cause")
	}
}
