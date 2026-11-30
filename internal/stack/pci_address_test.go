// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDevicePCIAddressRoundTrip(t *testing.T) {
	const input = `version: "0.5"
name: pci-placement
devices:
  nic:
    image: registry.example.com/team/test-nic:latest
vms:
  dpu:
    image: base
    devices:
      nic-client:
        source: nic
        port: client
        pci_address: "0000:03:00.0"
`
	for _, address := range []string{"0000:03:00.0", "0000:20:05.0", "0000:00:0a.0", "0000:ff:1f.0", ""} {
		data := strings.ReplaceAll(input, "0000:03:00.0", address)
		config, err := decode("/work/vm.yaml", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if config.VMs["dpu"].Devices["nic-client"].PCIAddress != address {
			t.Fatal("address lost during decode")
		}
		normalized, err := Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if address == "" && strings.Contains(string(normalized), "pci_address") {
			t.Fatalf("automatic address not omitted: %s", normalized)
		}
		again, err := decode("/work/vm.yaml", normalized)
		if err != nil {
			t.Fatal(err)
		}
		if again.VMs["dpu"].Devices["nic-client"].PCIAddress != address {
			t.Fatal("address lost during normalization")
		}
	}
	for _, value := range []string{"null", "123", "true", "[]", "{}", `"0000:03:00.1"`} {
		data := strings.ReplaceAll(input, `"0000:03:00.0"`, value)
		if _, err := decode("/work/vm.yaml", []byte(data)); err == nil {
			t.Fatalf("accepted %s", value)
		}
	}
	data := input + "      second: {source: nic, port: server, pci_address: \"0000:03:00.0\"}\n"
	if _, err := decode("/work/vm.yaml", []byte(data)); err == nil || !strings.Contains(err.Error(), "PCI address is assigned more than once") {
		t.Fatalf("duplicate address: %v", err)
	}
}

func TestPCIAddressChangesAttachmentIdentity(t *testing.T) {
	a := []domain.DeviceAttachment{{Name: "nic", PCIAddress: "0000:03:00.0"}}
	b := []domain.DeviceAttachment{{Name: "nic", PCIAddress: "0000:04:00.0"}}
	if sameDeviceAttachments(a, b) {
		t.Fatal("address change ignored")
	}
	if !sameDeviceAttachments(a, a) {
		t.Fatal("unchanged address differs")
	}
}

func TestMultifunctionPCIAddressRoundTrip(t *testing.T) {
	input := `version: "0.5"
name: multifunction
devices:
  nic: {image: registry.example.com/team/test-nic:latest}
vms:
  dpu:
    image: base
    devices:
      pf0: {source: nic, port: dpu, pci_address: "0000:01:00.0"}
      pf1: {source: nic, port: dpu-b, pci_address: "0000:01:00.1"}
`
	config, err := decode("/work/vm.yaml", []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	again, err := decode("/work/vm.yaml", normalized)
	if err != nil {
		t.Fatal(err)
	}
	for binding, address := range map[string]string{"pf0": "0000:01:00.0", "pf1": "0000:01:00.1"} {
		if again.VMs["dpu"].Devices[binding].PCIAddress != address {
			t.Fatalf("%s address lost", binding)
		}
	}
}
