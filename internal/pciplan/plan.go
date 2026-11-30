// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package pciplan assigns durable guest PCI positions independently of a
// hypervisor's command-line ordering. Counts are bounded by PCI addressing,
// not by per-device quotas.
package pciplan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// NetworkTopologyVersion identifies runtimes with durable PCI hotplug ports.
const NetworkTopologyVersion = 2

type Address struct {
	Bus      int `json:"bus"`
	Slot     int `json:"slot"`
	Function int `json:"function"`
}

func (a Address) String() string { return fmt.Sprintf("0000:%02x:%02x.%d", a.Bus, a.Slot, a.Function) }
func (a Address) Devfn() int     { return a.Slot*8 + a.Function }
func Parse(value string) (Address, error) {
	invalid := func() (Address, error) {
		return Address{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI address is invalid", Fields: []diagnostic.Field{{Label: "PCI address", Value: value}}, Hint: "use 0000:bb:ss.f with bus 00–ff, slot 00–1f, and function 0–7"}
	}
	if len(value) != 12 || value[:5] != "0000:" || value[7] != ':' || value[10] != '.' || strings.ToLower(value) != value {
		return invalid()
	}
	b, err := strconv.ParseUint(value[5:7], 16, 8)
	if err != nil {
		return Address{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI bus is invalid", Fields: []diagnostic.Field{{Label: "PCI address", Value: value}}, Cause: err}
	}
	s, err := strconv.ParseUint(value[8:10], 16, 8)
	if err != nil {
		return Address{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI slot is invalid", Fields: []diagnostic.Field{{Label: "PCI address", Value: value}}, Cause: err}
	}
	if s > 31 || value[11] < '0' || value[11] > '7' {
		return invalid()
	}
	return Address{int(b), int(s), int(value[11] - '0')}, nil
}

type Device struct {
	ID, Requested string
	VFs           int
}
type Assignment struct {
	ID      string  `json:"id"`
	Address Address `json:"address"`
	VFFirst int     `json:"vf_first,omitempty"`
	VFCount int     `json:"vf_count,omitempty"`
}

// Bus describes an additional root complex (Expander), a PCI bridge
// (Multislot), or a PCIe root port.
// Its number and upstream position remain allocated even when endpoints leave.
type Bus struct {
	Number    int     `json:"number"`
	Upstream  Address `json:"upstream"`
	Expander  bool    `json:"expander,omitempty"`
	Dormant   bool    `json:"dormant,omitempty"`
	Multislot bool    `json:"multislot,omitempty"`
}
type Layout struct {
	Platform string       `json:"platform"`
	Version  int          `json:"version"`
	Buses    []Bus        `json:"buses"`
	Devices  []Assignment `json:"devices"`
}

func (l *Layout) Lookup(id string) (Assignment, error) {
	if l != nil {
		for _, d := range l.Devices {
			if d.ID == id {
				return d, nil
			}
		}
	}
	return Assignment{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "device has no saved PCI position", Fields: []diagnostic.Field{{Label: "device", Value: id}}}
}
func BusName(bus int) string {
	if bus == 0 {
		return "pcie.0"
	}
	return fmt.Sprintf("vm-pci-bus-%d", bus)
}
func (a Address) QEMU() string { return fmt.Sprintf("0x%x.%d", a.Slot, a.Function) }

// Plan reserves every explicit request and retained assignment before placing
// new automatic devices. Freed positions are reused from the beginning.
func Plan(machine string, devices []Device, previous *Layout) (*Layout, error) {
	return PlanForPlatform(machine, devices, previous, "")
}

// PlanForPlatform reserves the selected machine's chipset positions. Existing
// maps retain their platform so reconciliation cannot silently change a board.
func PlanForPlatform(machine string, devices []Device, previous *Layout, platform string) (*Layout, error) {
	if previous != nil && previous.Platform != "" {
		if platform != "" && previous.Platform != platform {
			return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine platform conflicts with its saved PCI topology", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "saved platform", Value: previous.Platform}, {Label: "requested platform", Value: platform}}, Hint: "recreate the machine to change its platform"}
		}
		platform = previous.Platform
	}
	if platform == "" {
		platform = "q35"
	}
	result := &Layout{Version: 1, Platform: platform}
	used := map[Address]string{}
	collision := func(a Address, owner, other string) error { return Collision(machine, a, owner, other) }
	reserve := func(a Address, id string) error {
		if other, ok := used[a]; ok {
			return collision(a, id, other)
		}
		used[a] = id
		return nil
	}
	// Platform-owned slots cannot be moved. Disabling the implicit VGA frees
	// slot one; q35 still owns the host bridge and ICH9 functions.
	for f := 0; f < 8; f++ {
		used[Address{0, 0, f}] = "machine chipset (host bridge)"
	}
	if platform == "q35" {
		for _, f := range []int{0, 2, 3} {
			used[Address{0, 31, f}] = "machine chipset (ICH9)"
		}
	}
	ids := map[string]bool{}
	requested := map[string]Assignment{}
	for _, d := range devices {
		if d.ID == "" || ids[d.ID] {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI device identity is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: d.ID}, {Label: "expected identity", Value: "unique and non-empty"}}}
		}
		if d.VFs < 0 {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI VF count is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: d.ID}, {Label: "requested VF functions", Value: strconv.Itoa(d.VFs)}, {Label: "expected VF functions", Value: "zero or greater"}}}
		}
		ids[d.ID] = true
		if d.Requested != "" {
			a, err := Parse(d.Requested)
			if err != nil {
				return nil, err
			}
			if err := reserve(a, d.ID); err != nil {
				return nil, err
			}
			requested[d.ID] = Assignment{ID: d.ID, Address: a}
		}
	}
	retained := map[string]Assignment{}
	if previous != nil {
		if previous.Version != 1 {
			return nil, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "saved PCI layout version is unsupported", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "version", Value: fmt.Sprint(previous.Version)}}}
		}
		result.Buses = slices.Clone(previous.Buses)
		for _, d := range previous.Devices {
			if !ids[d.ID] {
				continue
			}
			if explicit, ok := requested[d.ID]; ok {
				if explicit.Address != d.Address {
					return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "explicit PCI request changes a saved hardware position", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: d.ID}, {Label: "saved PCI address", Value: d.Address.String()}, {Label: "requested PCI address", Value: explicit.Address.String()}}, Hint: "recreate the machine to change an existing device's PCI address"}
				}
				retained[d.ID] = d
				continue
			}
			if err := reserve(d.Address, d.ID); err != nil {
				return nil, err
			}
			retained[d.ID] = d
		}
	}
	// Reserve saved VF ranges before topology or new endpoint placement.
	for _, device := range devices {
		old, ok := retained[device.ID]
		if !ok {
			continue
		}
		if old.VFCount != device.VFs {
			return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device VF capacity changes a saved hardware position", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: device.ID}, {Label: "saved VF count", Value: fmt.Sprint(old.VFCount)}, {Label: "requested VF count", Value: fmt.Sprint(device.VFs)}}, Hint: "recreate the machine to change its VF capacity"}
		}
		for f := old.VFFirst; f < old.VFFirst+old.VFCount; f++ {
			if err := reserve(Address{old.Address.Bus, f / 8, f % 8}, device.ID+" VF"); err != nil {
				return nil, err
			}
		}
		if _, ok := requested[device.ID]; ok {
			requested[device.ID] = old
		}
	}
	// Exact PF requests include the full address range their package can expose.
	for _, device := range devices {
		a, explicit := requested[device.ID]
		if !explicit || device.VFs == 0 || a.VFCount != 0 {
			continue
		}
		first := a.Address.Devfn() + 1
		for _, other := range requested {
			if other.ID != a.ID && other.Address.Bus == a.Address.Bus {
				first = max(first, 8)
			}
		}
		found := false
		for ; first+device.VFs <= 256; first++ {
			free := true
			for f := first; f < first+device.VFs; f++ {
				if _, ok := used[Address{a.Address.Bus, f / 8, f % 8}]; ok {
					free = false
					break
				}
			}
			if !free {
				continue
			}
			a.VFFirst, a.VFCount = first, device.VFs
			for f := first; f < first+device.VFs; f++ {
				used[Address{a.Address.Bus, f / 8, f % 8}] = device.ID + " VF"
			}
			requested[device.ID] = a
			found = true
			break
		}
		if !found {
			return nil, exhaustedVFs(machine, a, device.VFs)
		}
	}
	if previous == nil {
		// A root near 128 divides the bus space across two root complexes, so a
		// single complex's 256 functions do not impose an artificial endpoint cap.
		multislot := map[int]bool{}
		requestedBuses := map[int]bool{}
		for _, d := range requested {
			requestedBuses[d.Address.Bus] = true
			if d.Address.Bus > 0 && d.Address.Slot != 0 {
				multislot[d.Address.Bus] = true
			}
		}
		pivot := 128
		for pivot > 0 && requestedBuses[pivot] {
			pivot--
		}
		if pivot == 0 {
			pivot = 129
			for pivot <= 255 && requestedBuses[pivot] {
				pivot++
			}
		}
		if pivot > 255 {
			return nil, exhausted(machine, "no free bus for the PCI expander root")
		}
		expanders := map[int]bool{pivot: true}
		// A removable endpoint must never supply function zero for topology
		// functions. Reserve whole occupied slots before allocating bridges.
		endpointSlots := map[Address]bool{}
		for address := range used {
			address.Function = 0
			endpointSlots[address] = true
		}
		upstreamAvailable := func(a Address) bool {
			zero := a
			zero.Function = 0
			_, occupied := used[a]
			return !occupied && !endpointSlots[zero]
		}
		rootNext := 0
		freeUpstream := func(parent int) (Address, error) {
			for fn := 0; fn < 256; fn++ {
				if parent == 0 && fn < rootNext {
					continue
				}
				a := Address{parent, fn / 8, fn % 8}
				if upstreamAvailable(a) {
					used[a] = "PCI topology"
					if parent == 0 {
						rootNext = fn + 1
					}
					return a, nil
				}
			}
			return Address{}, exhausted(machine, fmt.Sprintf("no free upstream PCI functions on bus %02x", parent))
		}
		for n := 1; n <= 255; n++ {
			if expanders[n] {
				a, err := freeUpstream(0)
				if err != nil {
					return nil, err
				}
				result.Buses = append(result.Buses, Bus{Number: n, Upstream: a, Expander: true})
			}
		}
		parent := 0
		for n := 1; n <= 255; n++ {
			if expanders[n] {
				parent = n
				continue
			}
			free := 0
			for f := 0; f < 256; f++ {
				if upstreamAvailable(Address{parent, f / 8, f % 8}) {
					free++
				}
			}
			if free == 0 || parent == 0 && free == 1 && n < 127 {
				a, err := freeUpstream(0)
				if err != nil {
					return nil, err
				}
				result.Buses = append(result.Buses, Bus{Number: n, Upstream: a, Expander: true})
				parent = n
				continue
			}
			a, err := freeUpstream(parent)
			if err != nil {
				return nil, err
			}
			result.Buses = append(result.Buses, Bus{Number: n, Upstream: a, Dormant: true, Multislot: multislot[n]})
		}
		slices.SortFunc(result.Buses, func(a, b Bus) int { return a.Number - b.Number })
	} else {
		for _, b := range result.Buses {
			if err := reserve(b.Upstream, fmt.Sprintf("PCI bus %02x", b.Number)); err != nil {
				return nil, err
			}
		}
	}
	busKinds := map[int]bool{0: true}
	expanderRoots := map[int]bool{}
	for _, b := range result.Buses {
		busKinds[b.Number] = b.Expander || b.Multislot
		expanderRoots[b.Number] = b.Expander
	}
	for _, d := range devices {
		assignment, found := requested[d.ID]
		if !found {
			assignment, found = retained[d.ID]
		}
		if !found {
			for bus := 1; bus <= 255 && !found; bus++ {
				expander, exists := busKinds[bus]
				if !exists || expander {
					continue
				}
				a := Address{bus, 0, 0}
				occupied := false
				for f := 0; f < 8; f++ {
					if _, ok := used[Address{bus, 0, f}]; ok {
						occupied = true
						break
					}
				}
				if occupied {
					continue
				}
				used[a] = d.ID
				assignment = Assignment{ID: d.ID, Address: a}
				found = true

			}
			if !found {
				return nil, exhausted(machine, "no free guest PCI endpoint positions")
			}
		}
		expander, exists := busKinds[assignment.Address.Bus]
		if expanderRoots[assignment.Address.Bus] || !exists || !expander && assignment.Address.Slot != 0 {
			return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "PCI request is incompatible with the saved bus topology", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: d.ID}, {Label: "PCI address", Value: assignment.Address.String()}}, Hint: "recreate the machine to change its bus topology"}
		}
		result.Devices = append(result.Devices, assignment)
	}
	for i, d := range devices {
		a := &result.Devices[i]
		if d.VFs == 0 || a.VFCount != 0 {
			continue
		}
		found := false
		firstFree := a.Address.Devfn() + 1
		for _, other := range result.Devices {
			if other.ID != a.ID && other.Address.Bus == a.Address.Bus {
				firstFree = max(8, firstFree)
				break
			}
		}
		for first := firstFree; first+d.VFs <= 256; first++ {
			free := true
			for f := first; f < first+d.VFs; f++ {
				if _, ok := used[Address{a.Address.Bus, f / 8, f % 8}]; ok {
					free = false
					break
				}
			}
			if !free {
				continue
			}
			a.VFFirst, a.VFCount = first, d.VFs
			for f := first; f < first+d.VFs; f++ {
				used[Address{a.Address.Bus, f / 8, f % 8}] = d.ID + " VF"
			}
			found = true
			break
		}
		if !found {
			return nil, exhaustedVFs(machine, *a, d.VFs)
		}
	}
	// Function zero is required for guest enumeration of multifunction slots.
	for _, a := range result.Devices {
		if a.Address.Function != 0 {
			zero := a.Address
			zero.Function = 0
			if _, ok := used[zero]; !ok {
				return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI function zero is missing", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: a.ID}, {Label: "expected PCI address", Value: zero.String()}}, Hint: "assign function zero before using other functions of the same slot"}
			}
		}
	}
	// Older saved layouts may share a slot with a removable endpoint.
	// Reject its removal rather than retaining bridges the guest cannot enumerate.
	for _, bus := range result.Buses {
		zero := bus.Upstream
		zero.Function = 0
		if _, ok := used[zero]; !ok {
			return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "PCI topology function zero is missing", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "PCI bus", Value: fmt.Sprintf("%02x", bus.Number)}, {Label: "expected PCI address", Value: zero.String()}}, Hint: "recreate the machine to rebuild its PCI topology"}
		}
	}
	activatePorts(result)
	return result, nil
}

// Reserve bus numbers without making every empty root port consume a guest
// interrupt vector. Keep a small pool for live additions, and grow it on the
// next launch. Previously materialized ports never disappear.
func activatePorts(layout *Layout) {
	needed := map[int]bool{}
	for _, d := range layout.Devices {
		needed[d.Address.Bus] = true
	}
	spares := 0
	for i := range layout.Buses {
		b := &layout.Buses[i]
		if b.Expander {
			continue
		}
		if needed[b.Number] {
			b.Dormant = false
		} else if !b.Multislot && (!b.Dormant || spares < 8) {
			b.Dormant = false
			spares++
		}
	}
	// Firmware numbers root ports consecutively within each root complex.
	// Preserve all predecessors of a materialized port in that complex.
	for i := len(layout.Buses) - 1; i >= 0; {
		end := i
		for i >= 0 && !layout.Buses[i].Expander {
			i--
		}
		active := false
		for j := end; j > i; j-- {
			active = active || !layout.Buses[j].Dormant
			if active {
				layout.Buses[j].Dormant = false
			}
		}
		i--
	}
}

// LiveCapacity counts the first free endpoint positions that can be filled
// without materializing a port. Later holes cannot bypass a dormant earlier
// position, because additions must fill from the beginning.
func LiveCapacity(layout *Layout) int {
	if layout == nil {
		return 0
	}
	occupied := map[int]bool{}
	for _, d := range layout.Devices {
		occupied[d.Address.Bus] = true
	}
	free := 0
	for _, b := range layout.Buses {
		if b.Expander || b.Multislot || occupied[b.Number] {
			continue
		}
		if b.Dormant {
			break
		}
		free++
	}
	return free
}
func exhausted(machine, reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "PCI topology is exhausted", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "reason", Value: reason}}, Hint: "free a PCI position or split the devices across machines"}
}

func exhaustedVFs(machine string, device Assignment, count int) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "PCI topology is exhausted", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "device", Value: device.ID}, {Label: "PF address", Value: device.Address.String()}, {Label: "requested VF functions", Value: strconv.Itoa(count)}, {Label: "bus functions", Value: "256"}, {Label: "reason", Value: "no contiguous PCI functions for the requested VFs"}}, Hint: "free PCI functions or place the device on another bus"}
}

// Collision reports both owners of a requested address.
func Collision(machine string, a Address, owner, other string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "PCI address is assigned more than once", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "PCI address", Value: a.String()}, {Label: "device", Value: owner}, {Label: "existing owner", Value: other}}, Hint: "choose a different pci_address or remove the conflicting attachment"}
}
