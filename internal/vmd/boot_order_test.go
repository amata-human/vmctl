// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestBootSelectionReportsDefaultAndPreservesAcceptedSource(t *testing.T) {
	machine := domain.Machine{BootOrder: []string{domain.BootNetwork, domain.BootDisk},
		BootIntent: &domain.BootIntent{ID: "accepted", Option: domain.BootOption{Source: domain.BootDisk}}}
	status := machineBootSelection(machine)
	if status.Pending.Device != domain.BootNetwork || status.Reserved == nil || status.Reserved.Device != domain.BootDisk {
		t.Fatalf("status=%+v", status)
	}
	machine.BootSetting = &domain.BootSetting{ID: "bmc", Lifetime: domain.BootPersistent, Option: domain.BootOption{Source: domain.BootDisk}}
	if status := machineBootSelection(machine); status.Pending.Device != domain.BootDisk {
		t.Fatalf("override=%+v", status)
	}
}

func TestClearingBMCSelectionRestoresConfiguredDefault(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
		m.BootOrder = []string{domain.BootNetwork, domain.BootDisk}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	selected, err := broker.SetOneTimeBootOption(t.Context(), 88, oneTimeBootOption{Source: domain.BootDisk})
	if err != nil {
		t.Fatal(err)
	}
	if selected.Pending.Device != domain.BootDisk {
		t.Fatalf("override=%+v", selected)
	}
	if _, err := broker.SetBootDevice(t.Context(), 88, domain.BootDisk); err != nil {
		t.Fatal(err)
	}
	selected, err = broker.BootSelection(t.Context(), 88)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Pending.Device != domain.BootNetwork {
		t.Fatalf("cleared selection=%+v", selected)
	}
	saved, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootSetting != nil || len(saved.BootOrder) != 2 || saved.BootOrder[0] != domain.BootNetwork {
		t.Fatalf("default was overwritten: %+v", saved)
	}
}
