// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"strings"
	"testing"
)

func TestDeviceNetworkSchemaRoundTrip(t *testing.T) {
	source := `version: "0.5"
name: lab
networks:
  fabric: {}
devices:
  nic:
    image: nvcr.io/acme/nic:latest
vms:
  dpu:
    image: base
    devices:
      nic:
        source: nic
        port: dpu
        network: fabric
`
	c, err := decode("/work/vm.yaml", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	again, err := decode("/work/vm.yaml", b)
	if err != nil {
		t.Fatal(err)
	}
	if again.VMs["dpu"].Devices["nic"].Network != "fabric" {
		t.Fatal("network lost")
	}
	delete(c.Networks, "fabric")
	err = c.Validate()
	want := "device uplink references an unknown network\n  VM: dpu\n  attachment: nic\n  network: fabric"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v", err)
	}
	legacy, err := decode("/work/vm.yaml", []byte(strings.ReplaceAll(source, "        network: fabric\n", "")))
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Validate(); err != nil {
		t.Fatal(err)
	}
	if legacy.VMs["dpu"].Devices["nic"].Network != "" {
		t.Fatal("legacy gained uplink")
	}
}
