// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

type fakeExportManager struct {
	runtime    domain.ExportRuntimeState
	publishErr error
	hideErr    error
	observeErr error
	publishes  int
	hides      int
}

func (*fakeExportManager) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	return domain.NetworkAttachment{}, nil
}
func (*fakeExportManager) Release(context.Context, domain.NetworkAttachment) error { return nil }
func (*fakeExportManager) Destroy(context.Context, domain.Network) error           { return nil }
func (m *fakeExportManager) Publish(context.Context, domain.Network, domain.NetworkExport) error {
	m.publishes++
	if m.publishErr != nil {
		return m.publishErr
	}
	m.runtime = domain.ExportRuntimePresent
	return nil
}
func (m *fakeExportManager) Hide(context.Context, domain.Network, domain.NetworkExport) error {
	m.hides++
	if m.hideErr != nil {
		return m.hideErr
	}
	m.runtime = domain.ExportRuntimeAbsent
	return nil
}
func (m *fakeExportManager) Observe(context.Context, domain.Network, domain.NetworkExport) (domain.ExportRuntimeState, error) {
	return m.runtime, m.observeErr
}

func TestNetworkExportAndHidePersistStableIdentity(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "default", Bridge: "vmbnetwork", MTU: 1500, CreatedAt: time.Now()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	manager := &fakeExportManager{runtime: domain.ExportRuntimeAbsent}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, manager, nil
	if code := c.Run(t.Context(), []string{"network", "export", "default"}); code != 0 {
		t.Fatalf("export code = %d, stderr = %q", code, stderr.String())
	}
	first, err := store.NetworkExport(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.DesiredState != domain.ExportVisible || first.OperationState != domain.ExportReady {
		t.Fatalf("export state = %#v", first)
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"unpublish", "default"}); code != 0 {
		t.Fatalf("hide code = %d, stderr = %q", code, stderr.String())
	}
	hidden, err := store.NetworkExport(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if hidden.ID != first.ID || hidden.HostInterface != first.HostInterface || hidden.HostMAC != first.HostMAC || hidden.DesiredState != domain.ExportHidden {
		t.Fatalf("hidden export identity changed: before %#v after %#v", first, hidden)
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"publish", "default"}); code != 0 {
		t.Fatalf("repair code = %d, stderr = %q", code, stderr.String())
	}
	repaired, err := store.NetworkExport(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repaired.ID != first.ID || repaired.HostInterface != first.HostInterface || repaired.HostMAC != first.HostMAC {
		t.Fatalf("repaired export identity changed: before %#v after %#v", first, repaired)
	}
}

func TestNetworkExportPermissionFailureRollsBackInitialIntent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	manager := &fakeExportManager{runtime: domain.ExportRuntimeAbsent, publishErr: &vmnetwork.HostPrivilegeError{
		Network: network.Name, Operation: "publish host veth", Err: errors.New("operation not permitted"),
	}}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, manager, nil
	if code := c.Run(t.Context(), []string{"network", "export", network.Name}); code != 1 {
		t.Fatalf("export code = %d, want 1", code)
	}
	wantPrefix := "vm: host privileges are required to export the network\n" +
		"  network: provisioning\n" +
		"  required capability: CAP_NET_ADMIN\n"
	if !strings.HasPrefix(stderr.String(), wantPrefix) || !strings.Contains(stderr.String(), "--state-dir "+store.Dir()+" network export provisioning") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if exports, err := store.ListNetworkExports(t.Context()); err != nil || len(exports) != 0 {
		t.Fatalf("exports after failed initial publish = %#v, %v", exports, err)
	}
}

func TestNetworkHidePermissionFailureKeepsVisibleIntent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	export := vmnetwork.NewExport(network, "export-id", time.Now())
	export.DesiredState = domain.ExportVisible
	export.OperationState = domain.ExportReady
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	manager := &fakeExportManager{runtime: domain.ExportRuntimePresent, hideErr: &vmnetwork.HostPrivilegeError{
		Network: network.Name, Operation: "withdraw host veth", Err: errors.New("operation not permitted"),
	}}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, manager, nil
	if code := c.Run(t.Context(), []string{"network", "unexport", network.Name}); code != 1 {
		t.Fatalf("unexport code = %d, want 1", code)
	}
	wantPrefix := "vm: host privileges are required to unexport the network\n" +
		"  network: provisioning\n" +
		"  required capability: CAP_NET_ADMIN\n"
	if !strings.HasPrefix(stderr.String(), wantPrefix) || !strings.Contains(stderr.String(), "--state-dir "+store.Dir()+" network unexport provisioning") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	got, err := store.NetworkExport(t.Context(), network.ID)
	if err != nil || got.DesiredState != domain.ExportVisible || got.OperationState != domain.ExportReady {
		t.Fatalf("export after failed hide = %#v, %v", got, err)
	}
}

func TestStackWarnsOnceWhenVisibleExportIsAbsent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, Stack: "lab"}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	export := vmnetwork.NewExport(network, "export-id", time.Now())
	export.DesiredState = domain.ExportVisible
	export.OperationState = domain.ExportReady
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	runtime := app.NewStackRuntime(app.StackRuntimeConfig{
		Store: store, ExportObserver: &fakeExportManager{runtime: domain.ExportRuntimeAbsent}, Emit: c.emitApplicationEvent,
	})
	if err := runtime.InspectNetworkExports(t.Context(), vmstack.Config{Name: "lab"}); err != nil {
		t.Fatal(err)
	}
	want := "warning: network \"provisioning\" was exported but its host veth is absent; run `vm network export provisioning` to repair it\n"
	if stderr.String() != want {
		t.Fatalf("warning = %q, want %q", stderr.String(), want)
	}
	if strings.Count(stderr.String(), "warning:") != 1 {
		t.Fatalf("warning count = %d", strings.Count(stderr.String(), "warning:"))
	}
}

func TestNetworkObservationCommandsPreserveOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(t.TempDir())
	createdAt := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	defaultNetwork := domain.Network{ID: "default-network-id", Name: "default", Bridge: "vmbdefault", MTU: 1500, CreatedAt: createdAt}
	provisioning := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 9000, CreatedAt: createdAt.Add(time.Second)}
	for _, network := range []domain.Network{defaultNetwork, provisioning} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	export := vmnetwork.NewExport(provisioning, "export-id", createdAt.Add(2*time.Second))
	export.DesiredState = domain.ExportVisible
	export.OperationState = domain.ExportReady
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, &fakeExportManager{runtime: domain.ExportRuntimeAttached}, nil

	if code := c.Run(t.Context(), []string{"network", "list"}); code != 0 {
		t.Fatalf("network list code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"ID", "default-netw", "default", "network-id", "provisioning", "visible", "attached", export.HostInterface, export.HostMAC} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("network list missing %q: %q", want, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"network", "inspect", "--format", "json", "provisioning"}); code != 0 {
		t.Fatalf("network inspect code = %d, stderr = %q", code, stderr.String())
	}
	var got networkExportView
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := networkExportView{NetworkExport: export, Network: provisioning.Name, Runtime: domain.ExportRuntimeAttached}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("network inspect JSON = %#v, want %#v", got, want)
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"network", "reconcile"}); code != 0 {
		t.Fatalf("network reconcile code = %d, stderr = %q", code, stderr.String())
	}
	if got := stdout.String(); got != "provisioning\tvisible\tattached\n" {
		t.Fatalf("network reconcile output = %q", got)
	}
}

func TestNetworkInspectRendersObservationDiagnosticExactly(t *testing.T) {
	var stdout, stderr bytes.Buffer
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, CreatedAt: time.Now().UTC()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	export := vmnetwork.NewExport(network, "export-id", time.Now().UTC())
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store, c.Network, c.Reconciler = store, &fakeExportManager{observeErr: errors.New("observe failed")}, nil
	if code := c.Run(t.Context(), []string{"network", "inspect", network.Name}); code != 1 {
		t.Fatalf("network inspect code = %d", code)
	}
	const want = "vm: network export could not be inspected\n  network: provisioning\n  hint: inspect host network state and retry 'vm network inspect provisioning'\n"
	if stderr.String() != want || stdout.Len() != 0 {
		t.Fatalf("network inspect output = %q, stderr = %q, want stderr %q", stdout.String(), stderr.String(), want)
	}
}
