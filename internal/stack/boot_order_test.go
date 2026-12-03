// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestBootOrderStackRoundTrip(t *testing.T) {
	for _, prefix := range []string{"vms:\n  host:\n    image: base\n", "version: \"1.0\"\nname: boot-order\nmachines:\n  host:\n    image: base\n"} {
		for _, order := range []string{"", "[{source: network}, {source: disk}]", "[{source: disk}, {source: network}]"} {
			field := ""
			var want []string
			if order != "" {
				field = "    boot_order: " + order + "\n"
				if strings.HasPrefix(order, "[{source: network}") {
					want = []string{"network", "disk"}
				} else {
					want = []string{"disk", "network"}
				}
			}
			config, err := decode("/tmp/boot-order/vm.yaml", []byte(prefix+field))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(config.VMs["host"].BootOrderSources(), want) {
				t.Fatalf("decoded=%v want=%v", config.VMs["host"].BootOrderSources(), want)
			}
			encoded, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			roundtrip, err := decode("/tmp/boot-order/vm.yaml", encoded)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(roundtrip.VMs["host"].BootOrderSources(), want) {
				t.Fatalf("roundtrip=%v want=%v", roundtrip.VMs["host"].BootOrderSources(), want)
			}
		}
		for _, invalid := range []string{"[]", "[network, disk]", "[true, disk]", "network", "null",
			"[{source: network}]", "[{source: network}, {source: network}]", "[{source: disk}, {source: media}]",
			"[{source: network}, {source: disk}, {source: network}]", "[{source: true}, {source: disk}]",
			"[{}, {source: disk}]", "[{source: network, nic: eth0}, {source: disk}]", "[{source: network}, null]"} {
			_, err := decode("/tmp/boot-order/vm.yaml", []byte(prefix+"    boot_order: "+invalid+"\n"))
			if err == nil {
				t.Fatalf("accepted boot_order: %s", invalid)
			}
		}
	}
	if got := stackDiffEffectForMachineField(machinespec.FieldBootOrder); got != stackDiffReconcile {
		t.Fatalf("effect=%s", got)
	}
	if got := machineDriftLabel(machinespec.FieldBootOrder); got != "default boot order" {
		t.Fatalf("label=%q", got)
	}
}

func TestBootOrderValidationDoesNotInspectEnvironmentNames(t *testing.T) {
	_, err := decode("/tmp/vm.yaml", []byte("vms:\n  boot_order:\n    image: base\n    env:\n      boot_order:\n        value: literal\n"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestStackUpBootOrderChangeDoesNotInterruptGuest(t *testing.T) {
	for _, machineState := range []domain.MachineState{domain.MachineRunning, domain.MachineFrozen} {
		for _, change := range []struct {
			name          string
			before, after []string
		}{
			{"add", nil, []string{domain.BootNetwork, domain.BootDisk}},
			{"reorder", []string{domain.BootNetwork, domain.BootDisk}, []string{domain.BootDisk, domain.BootNetwork}},
			{"remove", []string{domain.BootNetwork, domain.BootDisk}, nil},
		} {
			t.Run(string(machineState)+"/"+change.name, func(t *testing.T) {
				store := state.MustNew(t.TempDir())
				machine := matchingStackMachine(machineState, nil)
				machine.CPUs, machine.MemoryMiB = 2, 2048
				machine.BootOrder = slices.Clone(change.before)
				machine.Runtime = &domain.Runtime{QMPPath: "/qmp", BootID: "same-boot"}
				machine.BootSetting = &domain.BootSetting{ID: "bmc-selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}
				intent := bootselection.Reserve(machine, "accepted")
				machine.BootIntent = &intent
				if err := store.Add(t.Context(), machine); err != nil {
					t.Fatal(err)
				}
				machine, err := store.Resolve(t.Context(), machine.ID)
				if err != nil {
					t.Fatal(err)
				}
				runtime := &recordingRuntime{store: store}
				service := NewStackService(store, runtime)
				vm := VMConfig{CPUs: 2, MemoryMiB: 2048}
				for _, source := range change.after {
					vm.BootOrder = append(vm.BootOrder, BootOrderEntry{Source: source})
				}
				config := Config{Name: "demo", VMs: map[string]VMConfig{"node": vm}}
				for iteration := 0; iteration < 2; iteration++ {
					targets, err := service.ResolveUp(t.Context(), config)
					if err != nil {
						t.Fatal(err)
					}
					resolved := matchingResolvedStackMachine(machine, nil)
					resolved.Spec.BootOrder = slices.Clone(change.after)
					if _, err := service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}); err != nil {
						t.Fatal(err)
					}
				}
				wantEvents := []string{"update-boot-order:machine-id", "inspect-exports:demo", "inspect-exports:demo"}
				if !reflect.DeepEqual(runtime.events, wantEvents) {
					t.Fatalf("events=%v, want %v", runtime.events, wantEvents)
				}
				saved, err := store.Resolve(t.Context(), machine.ID)
				if err != nil {
					t.Fatal(err)
				}
				machine.BootOrder = slices.Clone(change.after)
				if !reflect.DeepEqual(saved, machine) {
					t.Fatalf("saved machine changed beyond boot order:\ngot: %+v\nwant: %+v", saved, machine)
				}
				if err := bootselection.Complete(&saved, intent.ID); err != nil {
					t.Fatal(err)
				}
				next := bootselection.Reserve(saved, "next")
				if !slices.Equal(next.DefaultBootOrder, change.after) {
					t.Fatalf("next boot default=%v, want %v", next.DefaultBootOrder, change.after)
				}
			})
		}
	}
}

func TestStackUpBootOrderChangeDoesNotBypassOtherDrift(t *testing.T) {
	for _, recreate := range []bool{false, true} {
		t.Run(map[bool]string{false: "restart", true: "recreate"}[recreate], func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			machine := matchingStackMachine(domain.MachineRunning, nil)
			machine.CPUs, machine.MemoryMiB = 2, 2048
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			runtime := &recordingRuntime{store: store}
			service := NewStackService(store, runtime)
			config := Config{Name: "demo", VMs: map[string]VMConfig{"node": {CPUs: 2, MemoryMiB: 2048}}}
			targets, err := service.ResolveUp(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			resolved := matchingResolvedStackMachine(machine, nil)
			resolved.Spec.BootOrder = []string{domain.BootNetwork, domain.BootDisk}
			if recreate {
				resolved.Spec.CPUModel = "changed"
			} else {
				resolved.Spec.CPUs = 4
			}
			_, err = service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}})
			if recreate {
				if want := "stack machine configuration changed\n  machine: node\n  changed field: CPU model\n  hint: run 'vm stack down' before recreating it"; err == nil || err.Error() != want {
					t.Fatalf("error=%v, want recreation", err)
				}
			} else {
				var restart *GuestRestartRequiredError
				if !errors.As(err, &restart) {
					t.Fatalf("error=%v, want restart authorization", err)
				}
			}
			if len(runtime.events) != 0 {
				t.Fatalf("preflight failure caused effects: %v", runtime.events)
			}
			saved, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.BootOrder != nil {
				t.Fatalf("preflight failure changed policy: %v", saved.BootOrder)
			}
		})
	}
}
