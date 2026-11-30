// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/state"
)

type fakeNetworkLinkManager struct {
	state     domain.NetworkLinkRuntimeState
	ensureErr error
	removeErr error
	ensures   int
	removes   int
}

func (m *fakeNetworkLinkManager) Observe(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) (domain.NetworkLinkRuntimeState, error) {
	return m.state, nil
}

func (m *fakeNetworkLinkManager) Ensure(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) error {
	m.ensures++
	if m.ensureErr != nil {
		return m.ensureErr
	}
	m.state = domain.NetworkLinkRuntimeReady
	return nil
}

func (m *fakeNetworkLinkManager) Remove(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) error {
	m.removes++
	if m.removeErr != nil {
		return m.removeErr
	}
	m.state = domain.NetworkLinkRuntimeAbsent
	return nil
}

func networkLinkTestCLI(t *testing.T, stdout, stderr *bytes.Buffer, linkRuntime *fakeNetworkLinkManager) (*testCLI, *state.Store, domain.Network) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, CreatedAt: time.Now().UTC()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	exports := &fakeExportManager{runtime: domain.ExportRuntimeAbsent}
	c := newTestCLI(stdout, stderr)
	c.Store, c.Network, c.NetworkExports, c.NetworkLinks, c.Reconciler = store, exports, exports, linkRuntime, nil
	return c, store, network
}

func TestNetworkLinkCLIWorkflowAndJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	linkRuntime := &fakeNetworkLinkManager{state: domain.NetworkLinkRuntimeAbsent}
	c, store, network := networkLinkTestCLI(t, &stdout, &stderr, linkRuntime)
	if code := c.Run(t.Context(), []string{"network", "link", "create", "--interface", "admin0", "--format", "json", network.Name}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	var created networkLinkView
	if err := json.Unmarshal(stdout.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Network != network.Name || created.ExternalInterface != "admin0" || created.Runtime != domain.NetworkLinkRuntimeReady || created.HostInterface == "" || created.ID == "" {
		t.Fatalf("created JSON = %#v", created)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"network", "link", "list"}); code != 0 {
		t.Fatalf("list code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"NETWORK", "provisioning", "admin0", "ready"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("list output missing %q: %q", want, stdout.String())
		}
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"network", "link", "inspect", "--format", "json", created.ID}); code != 0 {
		t.Fatalf("inspect code = %d, stderr = %q", code, stderr.String())
	}
	var inspected networkLinkView
	if err := json.Unmarshal(stdout.Bytes(), &inspected); err != nil || inspected.ID != created.ID {
		t.Fatalf("inspect JSON = %#v, %v", inspected, err)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"network", "link", "remove", network.Name}); code != 0 {
		t.Fatalf("remove code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "provisioning\n" || linkRuntime.removes != 1 {
		t.Fatalf("remove output = %q, calls = %d", stdout.String(), linkRuntime.removes)
	}
	if links, err := store.ListNetworkLinks(t.Context()); err != nil || len(links) != 0 {
		t.Fatalf("links after CLI removal = %#v, %v", links, err)
	}
}

func TestNetworkLinkCLIPermissionFailureRollsBackAndExplainsCapability(t *testing.T) {
	var stdout, stderr bytes.Buffer
	permission := &vmnetwork.HostPrivilegeError{Network: "provisioning", Operation: "configure host network link", Err: errors.New("operation not permitted")}
	linkRuntime := &fakeNetworkLinkManager{state: domain.NetworkLinkRuntimeAbsent, ensureErr: permission}
	c, store, network := networkLinkTestCLI(t, &stdout, &stderr, linkRuntime)
	if code := c.Run(t.Context(), []string{"network", "link", "create", "--interface", "admin0", network.Name}); code != 1 {
		t.Fatalf("create code = %d", code)
	}
	wantPrefix := "vm: host privileges are required to manage the network link\n" +
		"  network link: provisioning\n" +
		"  required capability: CAP_NET_ADMIN\n"
	if !strings.HasPrefix(stderr.String(), wantPrefix) || !strings.Contains(stderr.String(), "network link create --interface admin0 provisioning") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if links, err := store.ListNetworkLinks(t.Context()); err != nil || len(links) != 0 {
		t.Fatalf("links after failure = %#v, %v", links, err)
	}
	if exports, err := store.ListNetworkExports(t.Context()); err != nil || len(exports) != 0 {
		t.Fatalf("exports after failure = %#v, %v", exports, err)
	}
}

func TestNetworkLinkCLIRequiresInterfaceOption(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c, _, network := networkLinkTestCLI(t, &stdout, &stderr, &fakeNetworkLinkManager{})
	if code := c.Run(t.Context(), []string{"network", "link", "create", network.Name}); code != 2 {
		t.Fatalf("create code = %d", code)
	}
	if !strings.Contains(stderr.String(), "vm network link create --interface <interface>") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
