// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDefaultBootOrderAdapterUsesReservedPolicy(t *testing.T) {
	machine := domain.Machine{BootOrder: []string{domain.BootNetwork, domain.BootDisk}}
	intent := bootselection.Reserve(machine, "accepted")
	machine.BootIntent = &intent
	machine.BootOrder = []string{domain.BootDisk, domain.BootNetwork}
	request := startRequest(machine, domain.NetworkAttachment{}, backend.StartOptions{})
	if !request.BootPersistent || !request.BootOnceNetwork || !reflect.DeepEqual(request.BootOrder, intent.DefaultBootOrder) || request.ResetBootOrder != nil {
		t.Fatalf("default=%+v", request)
	}
	machine.BootIntent = nil
	machine.BootSetting = &domain.BootSetting{ID: "bmc", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}
	request = startRequest(machine, domain.NetworkAttachment{}, backend.StartOptions{})
	if request.BootPersistent || request.BootOnceNetwork || request.BootOrder != nil || !reflect.DeepEqual(request.ResetBootOrder, machine.BootOrder) {
		t.Fatalf("one-time disk=%+v", request)
	}
	machine.BootSetting.Lifetime = domain.BootPersistent
	request = startRequest(machine, domain.NetworkAttachment{}, backend.StartOptions{})
	if !request.BootPersistent || request.BootOrder != nil || request.ResetBootOrder != nil {
		t.Fatalf("persistent disk=%+v", request)
	}
	machine = mediaBootMachine()
	machine.BootOrder = []string{domain.BootNetwork, domain.BootDisk}
	request = startRequest(machine, domain.NetworkAttachment{}, backend.StartOptions{})
	if request.BootOnceVolumeID != "installer" || request.BootOrder != nil || !reflect.DeepEqual(request.ResetBootOrder, machine.BootOrder) {
		t.Fatalf("media=%+v", request)
	}
}
