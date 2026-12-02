// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"strings"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// RequestedPlatform is user intent, before a selected emulator resolves aliases.
// Options remain opaque and ordered: they are part of the hardware identity.
// This is an internal value, not a stack or artifact schema.
type RequestedPlatform struct {
	Architecture string
	Machine      string
	Options      string
}

func ParseRequestedPlatform(arch, machine string) (RequestedPlatform, error) {
	isa, err := architecture.Canonical(arch)
	if err != nil {
		return RequestedPlatform{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "guest platform architecture is unsupported", Cause: err}
	}
	name, options, hasOptions := strings.Cut(machine, ",")
	if name == "" {
		name = "q35"
		if isa == architecture.AArch64 {
			name = "virt"
		}
	}
	if hasOptions {
		options = "," + options
	}
	return RequestedPlatform{Architecture: isa, Machine: name, Options: options}, nil
}

func (p RequestedPlatform) MachineType() string { return p.Machine + p.Options }

// ResolvedPlatform records concrete hardware and the immutable emulator that
// resolved it. Package compatibility must never be used as restore identity.
type ResolvedPlatform struct {
	Requested RequestedPlatform
	Machine   string
	Runtime   QEMURuntime
}

// SameIdentity deliberately compares exact machine options, version, and build.
// Installation directories may differ between hosts.
func (p ResolvedPlatform) SameIdentity(other ResolvedPlatform) bool {
	return p.Requested.Architecture == other.Requested.Architecture && p.Machine == other.Machine &&
		p.Runtime.BuildID == other.Runtime.BuildID && p.Runtime.Version == other.Runtime.Version
}

// PlatformConstraints interprets legacy package declarations. A bare q35/virt
// selects a family; every other name selects one exact machine version.
// Package declarations do not constrain machine options.
type PlatformConstraints struct {
	architectures []string
	machines      []machineConstraint
}

type machineConstraint struct {
	family string
	exact  string
}

// ParsePlatformConstraints is the boundary from legacy OCI metadata into
// explicit family or exact-version selectors. It never resolves an alias.
func ParsePlatformConstraints(architectures, machines []string) (PlatformConstraints, error) {
	var constraints PlatformConstraints
	for _, arch := range architectures {
		isa, err := architecture.Canonical(arch)
		if err != nil {
			return PlatformConstraints{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "package platform architecture is unsupported", Cause: err}
		}
		constraints.architectures = append(constraints.architectures, isa)
	}
	for _, machine := range machines {
		selector := machineConstraint{exact: machine}
		if machine == "q35" || machine == "virt" {
			selector = machineConstraint{family: machine}
		}
		constraints.machines = append(constraints.machines, selector)
	}
	return constraints, nil
}

func (c PlatformConstraints) Accepts(p RequestedPlatform) bool {
	architectureMatches := false
	for _, arch := range c.architectures {
		if arch == p.Architecture {
			architectureMatches = true
		}
	}
	if !architectureMatches {
		return false
	}
	family := MachineTypeFamily(p.Machine)
	if (family == "q35" && p.Architecture != architecture.X86_64) || (family == "virt" && p.Architecture != architecture.AArch64) {
		return false
	}
	for _, selector := range c.machines {
		if selector.exact == p.Machine || (selector.family != "" && selector.family == family) {
			return true
		}
	}
	return false
}

// MayAccept checks intent without pretending an alias is a resolved version.
// Concrete constraints are deferred only when the requested family could
// resolve to that exact machine. Apply must still call Accepts after resolution.
func (c PlatformConstraints) MayAccept(p RequestedPlatform) bool {
	if c.Accepts(p) {
		return true
	}
	if p.Machine != "q35" && p.Machine != "virt" {
		return false
	}
	for _, selector := range c.machines {
		if selector.exact != "" && MachineTypeFamily(selector.exact) == p.Machine {
			candidate := p
			candidate.Machine = selector.exact
			if c.Accepts(candidate) {
				return true
			}
		}
	}
	return false
}

// BlueFieldBMCMachine selects the Moonraker peripheral layout on QEMU's AST2600 evaluation board.
const BlueFieldBMCMachine = "ast2600-evb,accel=tcg"

const BlueFieldBMCBoard = "bluefield3-bmc"
