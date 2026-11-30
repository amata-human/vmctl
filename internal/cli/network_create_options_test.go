// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestNetworkCreateOptionsPersistAndInspect(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		forward bool
	}{
		{name: "default"},
		{name: "enabled", args: []string{"--option", "forward-lldp=true"}, forward: true},
		{name: "disabled", args: []string{"--option", "forward-lldp=false"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			dir := t.TempDir()
			c.Store = state.MustNew(dir)
			args := append([]string{"network", "create", "--mtu", "9000"}, tt.args...)
			args = append(args, "fabric")
			if code := c.Run(t.Context(), args); code != 0 {
				t.Fatalf("create = %d: %s", code, &stderr)
			}
			if err := c.Store.Close(); err != nil {
				t.Fatal(err)
			}
			c.Store = state.MustNew(dir)
			t.Cleanup(func() {
				if err := c.Store.Close(); err != nil {
					t.Error(err)
				}
			})
			network, err := c.Store.ResolveNetwork(t.Context(), "fabric")
			if err != nil {
				t.Fatal(err)
			}
			if network.Options.ForwardLLDP != tt.forward || network.MTU != 9000 {
				t.Fatalf("saved network = %#v", network)
			}
			stdout.Reset()
			if code := c.Run(t.Context(), []string{"network", "inspect", "--format", "json", "fabric"}); code != 0 {
				t.Fatalf("inspect = %d: %s", code, &stderr)
			}
			var result struct {
				Network domain.Network `json:"network"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Network.Options.ForwardLLDP != tt.forward || !strings.Contains(stdout.String(), `"forward-lldp"`) {
				t.Fatalf("inspect JSON = %s", &stdout)
			}
			manager := &fakeExportManager{runtime: domain.ExportRuntimePresent}
			c.Network, c.NetworkExports, c.Reconciler = manager, manager, nil
			if err := c.Store.AddNetworkExport(t.Context(), domain.NetworkExport{
				ID: "export-id", NetworkID: network.ID, HostInterface: "vmxexport", NetworkInterface: "vmeexport",
				HostMAC: "02:00:00:00:00:01", MTU: network.MTU, DesiredState: domain.ExportVisible,
				OperationState: domain.ExportReady, CreatedAt: network.CreatedAt, UpdatedAt: network.CreatedAt,
			}); err != nil {
				t.Fatal(err)
			}
			stdout.Reset()
			if code := c.Run(t.Context(), []string{"network", "inspect", "--format", "json", "fabric"}); code != 0 {
				t.Fatalf("exported inspect = %d: %s", code, &stderr)
			}
			var exported networkExportView
			if err := json.Unmarshal(stdout.Bytes(), &exported); err != nil {
				t.Fatal(err)
			}
			if exported.Options.ForwardLLDP != tt.forward || !strings.Contains(stdout.String(), `"forward-lldp"`) {
				t.Fatalf("exported inspect JSON = %s", &stdout)
			}
		})
	}
}

func TestNetworkCreateRejectsInvalidOptionsBeforeSaving(t *testing.T) {
	for _, tt := range []struct {
		name   string
		values []string
		want   string
	}{
		{"missing value", []string{"forward-lldp"}, "network option requires a name and value\n  hint: use '--option forward-lldp=true' or '--option forward-lldp=false'"},
		{"missing name", []string{"=true"}, "network option requires a name and value\n  hint: use '--option forward-lldp=true' or '--option forward-lldp=false'"},
		{"unknown", []string{"forward-lld=true"}, "network option is unknown\n  option: forward-lld\n  supported options: forward-lldp"},
		{"empty value", []string{"forward-lldp="}, "network option value is invalid\n  option: forward-lldp\n  expected value: true or false"},
		{"invalid boolean", []string{"forward-lldp=yes"}, "network option value is invalid\n  option: forward-lldp\n  expected value: true or false"},
		{"extra equals", []string{"forward-lldp=true=false"}, "network option value is invalid\n  option: forward-lldp\n  expected value: true or false"},
		{"duplicate", []string{"forward-lldp=true", "forward-lldp=false"}, "network option is repeated\n  option: forward-lldp\n  hint: specify each network option once"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Store = state.MustNew(t.TempDir())
			args := []string{"network", "create"}
			for _, value := range tt.values {
				args = append(args, "--option", value)
			}
			args = append(args, "fabric")
			if code := c.Run(t.Context(), args); code != 2 {
				t.Fatalf("create = %d: %s", code, &stderr)
			}
			if stderr.String() != "vm: "+tt.want+"\n" {
				t.Fatalf("stderr = %q, want %q", stderr.String(), "vm: "+tt.want+"\n")
			}
			networks, err := c.Store.ListNetworks(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(networks) != 0 {
				t.Fatalf("invalid option created networks: %#v", networks)
			}
		})
	}
}
