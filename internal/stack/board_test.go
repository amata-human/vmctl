// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stack

import (
	"strings"
	"testing"
)

func TestBlueFieldStackBoard(t *testing.T) {
	const manifest = "version: '0.3'\nname: lab\nvms:\n  bmc:\n    board:\n      type: bluefield3-bmc\n    image: lab/flash:latest\n    firmware: ./vendor.mtd\n"
	c, err := decode("/lab/vm.yaml", []byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	if c.VMs["bmc"].Board.Type != "bluefield3-bmc" || c.VMs["bmc"].Firmware != "/lab/vendor.mtd" {
		t.Fatal(c.VMs["bmc"])
	}
	opts, err := decode("/lab/vm.yaml", []byte(strings.Replace(manifest, "      type:", "      options: {spi-model: example, fmc-model: mx66u51235f}\n      type:", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := opts.VMs["bmc"].WithBoardDefaults().MachineType; got != "ast2600-evb,accel=tcg,fmc-model=mx66u51235f,spi-model=example" {
		t.Fatal(got)
	}
	for _, bad := range []string{strings.Replace(manifest, "      type:", "      options: {accel: kvm}\n      type:", 1), strings.Replace(manifest, "      type:", "      options: {fmc-model: 8}\n      type:", 1), strings.Replace(manifest, "bluefield3-bmc", "unknown", 1), manifest + "    accelerator: kvm\n", manifest + "    machine_type: virt\n"} {
		if _, err := decode("/lab/vm.yaml", []byte(bad)); err == nil {
			t.Fatalf("unexpectedly accepted %s", bad)
		}
	}
}

func TestNestedBoardV1(t *testing.T) {
	const base = "version: '1.0'\nmachines:\n  bmc:\n    image: lab/flash:latest\n    firmware: ./vendor.mtd\n"
	for _, tc := range []struct {
		field string
		valid bool
	}{
		{"", true},
		{"board: {type: bluefield3-bmc}", true},
		{"board: {type: bluefield3-bmc, options: {fmc-model: mx66u51235f}}", true},
		{"board: bluefield3-bmc", false},
		{"board_options: {fmc-model: mx66u51235f}", false},
		{"board: {options: {}}", false},
		{"board: {type: bluefield3-bmc, options: {accel: kvm}}", false},
	} {
		t.Run(tc.field, func(t *testing.T) {
			c, err := decode("/lab/vm.yaml", []byte(base+"    "+tc.field+"\n"))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t, err=%v", tc.valid, err)
			}
			if tc.valid && (c.VMs["bmc"].Board == nil) != (tc.field == "") {
				t.Fatal("board selection lost during decoding")
			}
		})
	}
}

func TestBlueFieldBoardConflictDiagnostics(t *testing.T) {
	vm := VMConfig{Board: &BoardConfig{Type: "bluefield3-bmc"}, Firmware: "boot"}
	vm.Accelerator = "kvm"
	if err := vm.validateBoard(); err == nil || err.Error() != "bluefield3-bmc requires accelerator tcg, got \"kvm\"" {
		t.Fatalf("accelerator diagnostic: %v", err)
	}
	vm.Accelerator = ""
	vm.TPM = &TPMConfig{}
	if err := vm.validateBoard(); err == nil || err.Error() != "bluefield3-bmc does not support tpm" {
		t.Fatalf("TPM diagnostic: %v", err)
	}
}
