// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestNetworkOptionsSupportedAcrossStackFormats(t *testing.T) {
	for _, version := range []string{FormatVersion, FormatVersionV2, FormatVersionV3, FormatVersionV4, FormatVersionV5, FormatVersionV6, FormatVersionV7} {
		for _, tt := range []struct {
			name, declaration string
			present, forward  bool
		}{
			{name: "omitted"},
			{name: "empty", declaration: "    options: {}\n", present: true},
			{name: "disabled", declaration: "    options: {forward-lldp: false}\n", present: true},
			{name: "enabled", declaration: "    options: {forward-lldp: true}\n", present: true, forward: true},
		} {
			t.Run(version+"/"+tt.name, func(t *testing.T) {
				source := fmt.Sprintf("version: %q\nname: demo\nnetworks:\n  fabric:\n    mtu: 1500\n%s", version, tt.declaration)
				config, err := decode("/work/demo/vm.yaml", []byte(source))
				if err != nil {
					t.Fatal(err)
				}
				configured := config.Networks["fabric"]
				if (configured.Options != nil) != tt.present || configured.networkOptions().ForwardLLDP != tt.forward {
					t.Fatalf("options = %#v", configured.Options)
				}
				normalized, err := Marshal(config)
				if err != nil {
					t.Fatal(err)
				}
				if tt.present && !strings.Contains(string(normalized), fmt.Sprintf("forward-lldp: %t", tt.forward)) {
					t.Fatalf("normalized options missing: %s", normalized)
				}
				if !tt.present && strings.Contains(string(normalized), "options:") {
					t.Fatalf("normalization added an options mapping: %s", normalized)
				}
				again, err := decode("/work/demo/vm.yaml", normalized)
				if err != nil {
					t.Fatal(err)
				}
				if again.Networks["fabric"].networkOptions() != configured.networkOptions() {
					t.Fatalf("round-trip options = %#v", again.Networks["fabric"].Options)
				}
			})
		}
	}
}

func TestNetworkOptionsRejectInvalidYAML(t *testing.T) {
	for _, tt := range []struct{ name, declaration, want string }{
		{"null mapping", "options: null", `line 4: network "fabric" options must be a mapping`},
		{"scalar mapping", "options: true", `line 4: network "fabric" options must be a mapping`},
		{"sequence mapping", "options: []", `line 4: network "fabric" options must be a mapping`},
		{"string boolean", `options: {forward-lldp: "true"}`, `line 4: network "fabric" option forward-lldp must be a boolean`},
		{"legacy boolean", "options: {forward-lldp: yes}", `line 4: network "fabric" option forward-lldp must be a boolean`},
		{"number boolean", "options: {forward-lldp: 1}", `line 4: network "fabric" option forward-lldp must be a boolean`},
		{"null boolean", "options: {forward-lldp: null}", `line 4: network "fabric" option forward-lldp must be a boolean`},
		{"sequence boolean", "options: {forward-lldp: []}", `line 4: network "fabric" option forward-lldp must be a boolean`},
		{"unknown", "options: {forward-lld: true}", "yaml: unmarshal errors:\n  line 4: field forward-lld not found in type stack.NetworkOptionsConfig"},
		{"duplicate", "options: {forward-lldp: true, forward-lldp: false}", "yaml: unmarshal errors:\n  line 4: mapping key \"forward-lldp\" already defined at line 4"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decode("/work/demo/vm.yaml", []byte("name: demo\nnetworks:\n  fabric:\n    "+tt.declaration+"\n"))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("decode error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestNetworkOptionsRejectExternalConfiguration(t *testing.T) {
	for _, value := range []string{"{}", "{forward-lldp: false}", "{forward-lldp: true}"} {
		t.Run(value, func(t *testing.T) {
			_, err := decode("/work/demo/vm.yaml", []byte("name: demo\nnetworks:\n  fabric:\n    external: true\n    name: shared\n    options: "+value+"\n"))
			const want = `external network "fabric" cannot declare network options`
			if err == nil || err.Error() != want {
				t.Fatalf("decode error = %v, want %q", err, want)
			}
		})
	}
}

func TestNetworkOptionsValidationDiagnostic(t *testing.T) {
	path := writeConfig(t, "name: demo\nnetworks:\n  fabric:\n    options: {forward-lldp: 1}\n")
	_, err := Load(path)
	want := "stack file is invalid\n  source: " + path + "\n  location: line 4\n" +
		"  problem: network \"fabric\" option forward-lldp must be a boolean\n" +
		"  system error: line 4: network \"fabric\" option forward-lldp must be a boolean"
	if err == nil || err.Error() != want {
		t.Fatalf("Load error = %v, want %q", err, want)
	}
}

func TestResolveUpRejectsChangedNetworkOptions(t *testing.T) {
	for _, tt := range []struct {
		name      string
		current   bool
		requested *NetworkOptionsConfig
		external  bool
		changed   bool
	}{
		{name: "enable", requested: &NetworkOptionsConfig{ForwardLLDP: true}, changed: true},
		{name: "disable", current: true, requested: &NetworkOptionsConfig{}, changed: true},
		{name: "remove enabled option", current: true, changed: true},
		{name: "unchanged", current: true, requested: &NetworkOptionsConfig{ForwardLLDP: true}},
		{name: "legacy default"},
		{name: "explicit default", requested: &NetworkOptionsConfig{}},
		{name: "external inherits", current: true, external: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			saved := domain.Network{ID: "network-id", Name: "fabric", Bridge: "vmbfabric", MTU: 1500, Stack: "demo", Options: domain.NetworkOptions{ForwardLLDP: tt.current}}
			if err := store.AddNetwork(t.Context(), saved); err != nil {
				t.Fatal(err)
			}
			runtime := &recordingRuntime{}
			service := deterministicStackService(store, runtime)
			configured := NetworkConfig{Name: "fabric", MTU: 1500, Options: tt.requested, External: tt.external}
			targets, err := service.ResolveUp(t.Context(), Config{Name: "demo", Networks: map[string]NetworkConfig{"fabric": configured}})
			if tt.changed {
				want := fmt.Sprintf("stack network options changed\n  network: fabric\n  current forward-lldp: %t\n  requested forward-lldp: %t\n  hint: run 'vm stack down' before recreating it", tt.current, configured.networkOptions().ForwardLLDP)
				if err == nil || err.Error() != want {
					t.Fatalf("ResolveUp error = %v, want %q", err, want)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if targets.Networks()["fabric"].Options != saved.Options {
					t.Fatalf("resolved options = %#v", targets.Networks()["fabric"].Options)
				}
			}
			if len(runtime.events) != 0 {
				t.Fatalf("preflight mutated runtime: %v", runtime.events)
			}
		})
	}
}
