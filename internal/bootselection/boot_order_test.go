// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package bootselection

import (
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDefaultBootOrderBMCPrecedenceAndCompletion(t *testing.T) {
	for _, test := range []struct {
		name         string
		order        []string
		setting      *domain.BootSetting
		first, after string
	}{
		{name: "omitted", first: domain.BootDisk, after: domain.BootDisk},
		{name: "network default", order: []string{domain.BootNetwork, domain.BootDisk}, first: domain.BootNetwork, after: domain.BootNetwork},
		{name: "disk default", order: []string{domain.BootDisk, domain.BootNetwork}, first: domain.BootDisk, after: domain.BootDisk},
		{name: "one-time disk", order: []string{domain.BootNetwork, domain.BootDisk}, setting: &domain.BootSetting{ID: "bmc", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}, first: domain.BootDisk, after: domain.BootNetwork},
		{name: "persistent disk", order: []string{domain.BootNetwork, domain.BootDisk}, setting: &domain.BootSetting{ID: "bmc", Lifetime: domain.BootPersistent, Option: domain.BootOption{Source: domain.BootDisk}}, first: domain.BootDisk, after: domain.BootDisk},
		{name: "one-time network", order: []string{domain.BootDisk, domain.BootNetwork}, setting: &domain.BootSetting{ID: "bmc", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}, first: domain.BootNetwork, after: domain.BootDisk},
	} {
		t.Run(test.name, func(t *testing.T) {
			machine := domain.Machine{BootOrder: test.order, BootSetting: test.setting}
			intent := Reserve(machine, "first")
			if intent.Option.Source != test.first || !reflect.DeepEqual(intent.DefaultBootOrder, test.order) {
				t.Fatalf("reservation=%+v", intent)
			}
			machine.BootIntent = &intent
			if err := Complete(&machine, "first"); err != nil {
				t.Fatal(err)
			}
			next := Reserve(machine, "next")
			if next.Option.Source != test.after || !reflect.DeepEqual(machine.BootOrder, test.order) {
				t.Fatalf("next=%+v default=%v", next, machine.BootOrder)
			}
		})
	}
}

func TestReservationOwnsDefaultBootOrder(t *testing.T) {
	machine := domain.Machine{BootOrder: []string{domain.BootNetwork, domain.BootDisk}}
	intent := Reserve(machine, "accepted")
	machine.BootOrder[0] = domain.BootDisk
	if intent.DefaultBootOrder[0] != domain.BootNetwork {
		t.Fatal("accepted order changed with machine configuration")
	}
}
