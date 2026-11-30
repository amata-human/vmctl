// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/network"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
)

func TestNamedStackNICMACsFollowAttachmentName(t *testing.T) {
	service := stackApplication{}
	config := vmstack.Config{Version: vmstack.FormatVersionV1}
	networks := map[string]domain.Network{"shared": {ID: "network-id", Name: "shared"}}
	vm := vmstack.VMConfig{NICs: []vmstack.NICConfig{{Name: "right", Network: "shared"}, {Name: "left", Network: "shared"}}}
	nics, err := service.resolveMachineNICs(t.Context(), config, "node", vm, "machine-id", networks)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"right", "left"} {
		if nics[i].AttachmentName != name || nics[i].MAC != network.MACForAttachment("machine-id", domain.NamedNICAttachmentID(name)) {
			t.Fatalf("NIC does not use local attachment identity: %+v", nics[i])
		}
	}
	if nics[0].MAC == nics[1].MAC {
		t.Fatal("named NICs on the same network share a MAC")
	}
	networks["shared"] = domain.Network{ID: "replacement-network-id", Name: "shared"}
	vm.NICs[0], vm.NICs[1] = vm.NICs[1], vm.NICs[0]
	updated, err := service.resolveMachineNICs(t.Context(), config, "node", vm, "machine-id", networks)
	if err != nil {
		t.Fatal(err)
	}
	if updated[0].MAC != nics[1].MAC || updated[1].MAC != nics[0].MAC {
		t.Fatalf("reorder or network replacement changed MACs: %+v", updated)
	}
}

func TestLegacyStackNICIdentityKeepsNetworkSemantics(t *testing.T) {
	service := stackApplication{}
	config := vmstack.Config{Version: vmstack.FormatVersionV7}
	networks := map[string]domain.Network{"shared": {ID: "network-id", Name: "shared"}}
	vm := vmstack.VMConfig{NICs: []vmstack.NICConfig{{Network: "shared"}}}
	nics, err := service.resolveMachineNICs(t.Context(), config, "node", vm, "machine-id", networks)
	if err != nil {
		t.Fatal(err)
	}
	if nics[0].AttachmentName != "" || nics[0].MAC != network.MACForAttachment("machine-id", "network-id") {
		t.Fatalf("legacy MAC identity changed: %+v", nics)
	}
	vm.NICs = append(vm.NICs, vm.NICs[0])
	_, err = service.resolveMachineNICs(t.Context(), config, "node", vm, "machine-id", networks)
	if err == nil || err.Error() != "network is attached more than once\n  machine: node\n  network: shared\n  hint: specify each network only once" {
		t.Fatalf("legacy duplicate network diagnostic changed: %v", err)
	}
}
