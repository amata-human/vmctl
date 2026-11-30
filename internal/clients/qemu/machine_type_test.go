// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import "testing"

func TestResolveMachineTypeAliasesAndOptions(t *testing.T) {
	listing := "Supported machines are:\nq35 Standard PC (alias of pc-q35-11.1)\npc-q35-11.1 Standard PC\nvirt Virtual machine (alias of virt-11.1)\nvirt-11.1 Virtual machine\nvirt-10.2 Virtual machine\n"
	for requested, want := range map[string]string{"q35": "pc-q35-11.1", "virt,virtualization=on": "virt-11.1,virtualization=on", "virt-10.2": "virt-10.2"} {
		got, err := resolveMachineType(requested, listing)
		if err != nil || got != want {
			t.Fatalf("%q => %q: %v", requested, got, err)
		}
	}
	_, err := resolveMachineType("pc-q35-99.0", listing)
	want := "QEMU machine type is unavailable\n  machine type: pc-q35-99.0\n  available machine types: pc-q35-11.1, q35, virt, virt-10.2, virt-11.1\n  hint: choose a machine type supported by the selected QEMU runtime"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v", err)
	}
}

func TestResolveMachineTypeUsesAdvertisedAliases(t *testing.T) {
	listing := "Supported machines are:\nboard Board (alias of unrelated-7)\nunrelated-7 Board\nboard-99 Different board\n"
	for request, want := range map[string]string{"board,flag=on": "unrelated-7,flag=on", "board-99": "board-99"} {
		got, err := resolveMachineType(request, listing)
		if err != nil || got != want {
			t.Fatalf("%s: got %q, %v; want %q", request, got, err, want)
		}
	}
}

func TestResolveMachineTypeRejectsInvalidAliasTargets(t *testing.T) {
	for _, test := range []struct{ listing, problem string }{
		{"board Board (alias of absent)\n", "alias target is not advertised"},
		{"board Board (alias of peer)\npeer Board (alias of board)\n", "aliases contain a cycle"},
		{"board Board (alias of absent\n", "alias target is malformed"},
		{"board Board\nboard Another board\n", "machine type is repeated"},
	} {
		_, err := resolveMachineType("board", test.listing)
		want := "QEMU machine type listing is invalid\n  machine type: board\n  problem: " + test.problem
		if err == nil || err.Error() != want {
			t.Fatalf("got %v; want %s", err, want)
		}
	}
}
