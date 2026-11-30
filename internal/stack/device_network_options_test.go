// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"reflect"
	"testing"
)

func TestDeviceImagesAndNetworkOptionsRoundTrip(t *testing.T) {
	data := []byte(`version: "0.5"
name: lab
networks:
  fabric:
    options:
      forward-lldp: true
devices:
  simple0:
    image: nvcr.io/acme/simple:1.0.0
vms:
  host0:
    image: base
    nics:
      - network: fabric
    devices:
      simple:
        source: simple0
        port: left
`)
	config, err := decode("/work/lab/vm.yaml", data)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	if config.Devices["simple0"].Image != "nvcr.io/acme/simple:1.0.0" || !config.Networks["fabric"].networkOptions().ForwardLLDP {
		t.Fatal("device image or network options were lost")
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	again, err := decode("/work/lab/vm.yaml", normalized)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.Devices, again.Devices) || !reflect.DeepEqual(config.Networks, again.Networks) || !reflect.DeepEqual(config.VMs["host0"].Devices, again.VMs["host0"].Devices) {
		t.Fatal("device image or network options changed during normalization")
	}
}
