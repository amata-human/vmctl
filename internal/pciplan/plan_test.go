// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package pciplan

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func placement(t *testing.T, l *Layout, id string) Assignment {
	t.Helper()
	d, err := l.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDormantPortsPreserveCapacityWithoutGuestInterrupts(t *testing.T) {
	initial, err := Plan("node", []Device{{ID: "disk"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(initial.Buses) != 255 || LiveCapacity(initial) != 8 {
		t.Fatalf("buses=%d live capacity=%d", len(initial.Buses), LiveCapacity(initial))
	}
	var inventory []Device
	for i := 0; i < 64; i++ {
		inventory = append(inventory, Device{ID: fmt.Sprintf("nic-%d", i)})
	}
	inventory = append([]Device{{ID: "disk"}}, inventory...)
	grown, err := Plan("node", inventory, initial)
	if err != nil {
		t.Fatal(err)
	}
	if LiveCapacity(grown) != 8 || placement(t, grown, "disk").Address != placement(t, initial, "disk").Address {
		t.Fatal("launch did not grow ports while preserving the disk")
	}
	shrunk, err := Plan("node", []Device{{ID: "disk"}}, grown)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(grown.Buses, shrunk.Buses) {
		t.Fatal("removal changed materialized bus topology")
	}
}

func TestLiveCapacityDoesNotSkipAnEarlierDormantPort(t *testing.T) {
	layout := &Layout{Buses: []Bus{{Number: 1}, {Number: 2, Dormant: true}, {Number: 3}}}
	if got := LiveCapacity(layout); got != 1 {
		t.Fatalf("live capacity=%d, want 1", got)
	}
	layout.Devices = []Assignment{{ID: "disk", Address: Address{Bus: 1}}}
	if got := LiveCapacity(layout); got != 0 {
		t.Fatalf("live capacity=%d, want 0", got)
	}
}
func TestExplicitRequestsPrecedeEveryAutomaticDevice(t *testing.T) {
	inventory := []Device{{ID: "disk"}, {ID: "nic"}, {ID: "package", Requested: "0000:01:00.0"}, {ID: "volume"}, {ID: "tpm"}}
	l, err := Plan("node", inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	for id, bus := range map[string]int{"package": 1, "disk": 2, "nic": 3, "volume": 4, "tpm": 5} {
		if got := placement(t, l, id).Address; got != (Address{bus, 0, 0}) {
			t.Fatalf("%s = %s", id, got)
		}
	}
}
func TestCollisionDiagnosticNamesBothOwners(t *testing.T) {
	_, err := Plan("node", []Device{{ID: "mlx5", Requested: "0000:20:05.0"}, {ID: "storage", Requested: "0000:20:05.0"}}, nil)
	want := "PCI address is assigned more than once\n  machine: node\n  PCI address: 0000:20:05.0\n  device: storage\n  existing owner: mlx5\n  hint: choose a different pci_address or remove the conflicting attachment"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v; want %s", err, want)
	}
}
func TestFullAddressRangeAndPlatformReservations(t *testing.T) {
	for _, address := range []string{"0000:00:0a.0", "0000:01:05.0", "0000:20:1f.0", "0000:80:00.0", "0000:80:1f.0", "0000:ff:1f.0"} {
		l, err := Plan("node", []Device{{ID: "native", Requested: address}}, nil)
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		if placement(t, l, "native").Address.String() != address {
			t.Fatal("explicit request moved")
		}
		for _, bus := range l.Buses {
			if bus.Number == placement(t, l, "native").Address.Bus && bus.Expander {
				t.Fatalf("%s: endpoint was placed directly on an expander root", address)
			}
		}
	}
	for _, address := range []string{"0000:00:00.0", "0000:00:1f.0"} {
		_, err := Plan("node", []Device{{ID: "native", Requested: address}}, nil)
		if err == nil || !strings.Contains(err.Error(), "machine chipset") {
			t.Fatalf("%s: %v", address, err)
		}
	}
}

func TestExactRequestsCanOccupyTheLowerHalfOfTheBusSpace(t *testing.T) {
	var inventory []Device
	for bus := 1; bus <= 128; bus++ {
		inventory = append(inventory, Device{ID: fmt.Sprintf("device-%d", bus), Requested: fmt.Sprintf("0000:%02x:00.0", bus)})
	}
	if _, err := Plan("node", inventory, nil); err != nil {
		t.Fatal(err)
	}
}
func TestRemovalReorderingAndReadditionPreserveSurvivors(t *testing.T) {
	initial, err := Plan("node", []Device{{ID: "a"}, {ID: "b"}, {ID: "c"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	var loaded Layout
	if err := json.Unmarshal(encoded, &loaded); err != nil {
		t.Fatal(err)
	}
	removed, err := Plan("node", []Device{{ID: "c"}, {ID: "a"}}, &loaded)
	if err != nil {
		t.Fatal(err)
	}
	added, err := Plan("node", []Device{{ID: "d"}, {ID: "c"}, {ID: "a"}}, removed)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "c"} {
		if placement(t, initial, id) != placement(t, added, id) {
			t.Fatalf("%s moved", id)
		}
	}
	if placement(t, added, "d").Address != placement(t, initial, "b").Address {
		t.Fatal("addition did not fill the first hole")
	}
	if !reflect.DeepEqual(initial.Buses, added.Buses) {
		t.Fatal("supporting topology changed")
	}
	if len(initial.Devices) != 3 || initial.Devices[1].ID != "b" {
		t.Fatal("previous layout was mutated")
	}
}
func TestDeviceCountsBeyondFormerLimits(t *testing.T) {
	var devices []Device
	for i := 0; i < 64; i++ {
		for _, kind := range []string{"nic", "volume", "native"} {
			devices = append(devices, Device{ID: fmt.Sprintf("%s-%d", kind, i)})
		}
	}
	l, err := Plan("node", devices, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Devices) != 192 {
		t.Fatal("devices lost")
	}
	seen := map[Address]bool{}
	for _, d := range l.Devices {
		if seen[d.Address] {
			t.Fatalf("collision at %s", d.Address)
		}
		seen[d.Address] = true
	}
}
func TestRetainedPositionConflictsWithNewExplicitRequest(t *testing.T) {
	initial, err := Plan("node", []Device{{ID: "disk"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Plan("node", []Device{{ID: "disk"}, {ID: "native", Requested: "0000:01:00.0"}}, initial)
	if err == nil || !strings.Contains(err.Error(), "existing owner: native") || !strings.Contains(err.Error(), "device: disk") {
		t.Fatalf("error=%v", err)
	}
}
func TestVFRangesAreDisjointAndPersisted(t *testing.T) {
	inventory := []Device{{ID: "pf0", Requested: "0000:01:00.0", VFs: 16}, {ID: "pf1", Requested: "0000:01:00.1", VFs: 16}}
	l, err := Plan("node", inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, b := placement(t, l, "pf0"), placement(t, l, "pf1")
	if a.VFFirst != 8 || b.VFFirst != 24 {
		t.Fatalf("ranges: %+v/%+v", a, b)
	}
	again, err := Plan("node", []Device{inventory[1], inventory[0]}, l)
	if err != nil {
		t.Fatal(err)
	}
	if placement(t, again, "pf0") != a || placement(t, again, "pf1") != b {
		t.Fatal("VF ranges changed")
	}
	inventory = append(inventory, Device{ID: "conflict", Requested: "0000:01:01.0"})
	if _, err := Plan("node", inventory, l); err == nil || !strings.Contains(err.Error(), "VF") {
		t.Fatalf("VF collision not detected: %v", err)
	}
}
func TestMissingFunctionZeroDiagnostic(t *testing.T) {
	_, err := Plan("node", []Device{{ID: "pf1", Requested: "0000:ff:1f.1"}}, nil)
	want := "PCI function zero is missing\n  machine: node\n  device: pf1\n  expected PCI address: 0000:ff:1f.0\n  hint: assign function zero before using other functions of the same slot"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v", err)
	}
}

func TestAddressSyntaxAndMachineOwnedPositions(t *testing.T) {
	for _, value := range []string{"03:00.0", "0001:03:00.0", "0000:00:20.0", "0000:ff:1f.8", "0000:0D:00.0", " 0000:03:00.0"} {
		if _, err := Parse(value); err == nil {
			t.Fatalf("accepted %q", value)
		}
	}
	l, err := PlanForPlatform("arm", []Device{{ID: "native", Requested: "0000:00:1f.0"}}, nil, "virt")
	if err != nil {
		t.Fatal(err)
	}
	if placement(t, l, "native").Address != (Address{0, 31, 0}) {
		t.Fatal("ARM root slot was moved")
	}
	if _, err := PlanForPlatform("x86", []Device{{ID: "native", Requested: "0000:00:1f.0"}}, nil, "q35"); err == nil {
		t.Fatal("overwrote ICH9")
	}
	if _, err := PlanForPlatform("x86", []Device{{ID: "native", Requested: "0000:00:1f.7"}}, nil, "q35"); err != nil {
		t.Fatal(err)
	}
}

func TestPlannerDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name     string
		devices  []Device
		previous *Layout
		platform string
		want     string
	}{
		{name: "identity", devices: []Device{{ID: "same"}, {ID: "same"}}, want: "PCI device identity is invalid\n  machine: node\n  device: same\n  expected identity: unique and non-empty"},
		{name: "negative VFs", devices: []Device{{ID: "pf", VFs: -1}}, want: "PCI VF count is invalid\n  machine: node\n  device: pf\n  requested VF functions: -1\n  expected VF functions: zero or greater"},
		{name: "version", previous: &Layout{Version: 9}, want: "saved PCI layout version is unsupported\n  machine: node\n  version: 9"},
		{name: "platform", previous: &Layout{Version: 1, Platform: "q35"}, platform: "virt", want: "machine platform conflicts with its saved PCI topology\n  machine: node\n  saved platform: q35\n  requested platform: virt\n  hint: recreate the machine to change its platform"},
		{name: "changed explicit address", devices: []Device{{ID: "pf", Requested: "0000:02:00.0"}}, previous: &Layout{Version: 1, Devices: []Assignment{{ID: "pf", Address: Address{1, 0, 0}}}}, want: "explicit PCI request changes a saved hardware position\n  machine: node\n  device: pf\n  saved PCI address: 0000:01:00.0\n  requested PCI address: 0000:02:00.0\n  hint: recreate the machine to change an existing device's PCI address"},
		{name: "changed VF capacity", devices: []Device{{ID: "pf", VFs: 8}}, previous: &Layout{Version: 1, Devices: []Assignment{{ID: "pf", Address: Address{1, 0, 0}, VFCount: 4, VFFirst: 1}}}, want: "device VF capacity changes a saved hardware position\n  machine: node\n  device: pf\n  saved VF count: 4\n  requested VF count: 8\n  hint: recreate the machine to change its VF capacity"},
		{name: "incompatible bus", devices: []Device{{ID: "pf", Requested: "0000:01:01.0"}}, previous: &Layout{Version: 1, Buses: []Bus{{Number: 1, Upstream: Address{0, 1, 0}}}}, want: "PCI request is incompatible with the saved bus topology\n  machine: node\n  device: pf\n  PCI address: 0000:01:01.0\n  hint: recreate the machine to change its bus topology"},
		{name: "endpoint exhaustion", devices: []Device{{ID: "disk"}}, previous: &Layout{Version: 1}, want: "PCI topology is exhausted\n  machine: node\n  reason: no free guest PCI endpoint positions\n  hint: free a PCI position or split the devices across machines"},
		{name: "VF exhaustion", devices: []Device{{ID: "pf", VFs: 256}}, want: "PCI topology is exhausted\n  machine: node\n  device: pf\n  PF address: 0000:01:00.0\n  requested VF functions: 256\n  bus functions: 256\n  reason: no contiguous PCI functions for the requested VFs\n  hint: free PCI functions or place the device on another bus"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := PlanForPlatform("node", test.devices, test.previous, test.platform)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error=%v; want %s", err, test.want)
			}
		})
	}
	var absent *Layout
	if _, err := absent.Lookup("disk"); err == nil || err.Error() != "device has no saved PCI position\n  device: disk" {
		t.Fatalf("lookup error=%v", err)
	}
}

func TestAddressDiagnostics(t *testing.T) {
	for _, test := range []struct{ value, want string }{
		{"03:00.0", "PCI address is invalid\n  PCI address: 03:00.0\n  hint: use 0000:bb:ss.f with bus 00–ff, slot 00–1f, and function 0–7"},
		{"0000:zz:00.0", "PCI bus is invalid\n  PCI address: 0000:zz:00.0\n  system error: strconv.ParseUint: parsing \"zz\": invalid syntax"},
		{"0000:03:zz.0", "PCI slot is invalid\n  PCI address: 0000:03:zz.0\n  system error: strconv.ParseUint: parsing \"zz\": invalid syntax"},
	} {
		_, err := Parse(test.value)
		if err == nil || err.Error() != test.want {
			t.Fatalf("%s: %v; want %s", test.value, err, test.want)
		}
	}
}

func TestRemovingRootEndpointPreservesTopologyFunctionZero(t *testing.T) {
	inventory := []Device{{ID: "native", Requested: "0000:00:02.0"}}
	for i := 0; i < 14; i++ {
		inventory = append(inventory, Device{ID: fmt.Sprintf("disk-%d", i)})
	}
	initial, err := Plan("node", inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := Plan("node", inventory[1:], initial)
	if err != nil {
		t.Fatal(err)
	}
	for _, device := range removed.Devices {
		if device.Address != placement(t, initial, device.ID).Address {
			t.Fatalf("survivor moved: %s", device.ID)
		}
	}
	upstream := map[Address]bool{}
	for _, bus := range removed.Buses {
		upstream[bus.Upstream] = true
	}
	for _, bus := range removed.Buses {
		zero := bus.Upstream
		zero.Function = 0
		if !upstream[zero] {
			t.Fatalf("bus %02x at %s lost its topology-owned function zero", bus.Number, bus.Upstream)
		}
	}
}

func TestRemovingFunctionZeroFromLegacyTopologyIsRejected(t *testing.T) {
	previous := &Layout{Version: 1, Platform: "q35", Buses: []Bus{{Number: 1, Upstream: Address{Slot: 2, Function: 1}}}, Devices: []Assignment{{ID: "native", Address: Address{Slot: 2}}, {ID: "disk", Address: Address{Bus: 1}}}}
	if _, err := Plan("node", []Device{{ID: "native"}, {ID: "disk"}}, previous); err != nil {
		t.Fatal(err)
	}
	_, err := Plan("node", []Device{{ID: "disk"}}, previous)
	want := "PCI topology function zero is missing\n  machine: node\n  PCI bus: 01\n  expected PCI address: 0000:00:02.0\n  hint: recreate the machine to rebuild its PCI topology"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}
