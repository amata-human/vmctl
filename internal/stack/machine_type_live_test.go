// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stack

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"testing"
)

func TestStackLiveNICSupportsPinnedQ35(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{{"q35", true}, {"pc-q35-11.1", true}, {"pc-q35-10.2,usb=off", true}, {"virt-11.1", false}, {"pc", false}} {
		m := domain.Machine{Arch: "x86_64", MachineType: tc.name, State: domain.MachineRunning, Runtime: &domain.Runtime{NetworkTopologyVersion: pciplan.NetworkTopologyVersion, Hardware: &pciplan.Layout{}}}
		if got := stackMachineCanAttachLive(m); got != tc.want {
			t.Errorf("machine %s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestResolvedRuntimeBindingDoesNotRestartRunningLegacyGuest(t *testing.T) {
	for _, state := range []domain.MachineState{domain.MachineRunning, domain.MachineStopped} {
		t.Run(string(state), func(t *testing.T) {
			machine := domain.Machine{ID: "node", Name: "node", State: state, Arch: "x86_64", MachineType: "pc-q35-11.1", CPUs: 2, MemoryMiB: 2048}
			spec := machinespec.ResolvedMachineSpec{ID: machine.ID, Name: machine.Name, Arch: machine.Arch, MachineType: machine.MachineType, CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, Platform: &domain.ResolvedPlatform{Machine: machine.MachineType, Runtime: domain.QEMURuntime{MachineType: machine.MachineType, BuildID: "prepared", Version: "11.1.0"}}}
			plan, err := planStackMachineResources(spec, machine)
			if err != nil {
				t.Fatal(err)
			}
			if plan.changed != (state == domain.MachineStopped) {
				t.Fatalf("unexpected runtime-only resource change: %+v", plan)
			}
			if state == domain.MachineStopped && (plan.desired.QEMU == nil || plan.desired.QEMU.BuildID != "prepared") {
				t.Fatal("stopped guest lost launch identity")
			}
		})
	}
}
