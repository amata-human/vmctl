// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package bootselection

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"strings"
	"testing"
)

func TestReservedBootOptionCompletion(t *testing.T) {
	for _, source := range []string{domain.BootDisk, domain.BootNetwork, domain.BootMedia} {
		for _, lifetime := range []string{domain.BootOnce, domain.BootPersistent} {
			for _, newer := range []bool{false, true} {
				t.Run(source+"/"+lifetime+map[bool]string{false: "/same", true: "/new"}[newer], func(t *testing.T) {
					option := domain.BootOption{Source: source}
					if source == domain.BootMedia {
						option.Media = &domain.MediaBootSelection{MediaID: "media", BMCID: "bmc", SHA256: strings.Repeat("a", 64)}
					}
					m := domain.Machine{BootSetting: &domain.BootSetting{ID: "first", Lifetime: lifetime, Option: option}}
					intent := Reserve(m, "accepted")
					m.BootIntent = &intent
					if newer {
						m.BootSetting = &domain.BootSetting{ID: "second", Lifetime: lifetime, Option: option}
					}
					if err := Complete(&m, "other"); err == nil {
						t.Fatal("superseded worker completed intent")
					}
					if m.BootIntent == nil || m.BootSetting == nil {
						t.Fatal("failed completion mutated selection")
					}
					if err := Complete(&m, "accepted"); err != nil {
						t.Fatal(err)
					}
					if m.BootIntent != nil {
						t.Fatal("completed intent remains armed")
					}
					if (m.BootSetting == nil) != (lifetime == domain.BootOnce && !newer) {
						t.Fatalf("setting after completion = %#v", m.BootSetting)
					}
				})
			}
		}
	}
}

func TestReservationOwnsMediaIdentity(t *testing.T) {
	m := domain.Machine{BootSetting: &domain.BootSetting{ID: "first", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: &domain.MediaBootSelection{MediaID: "first"}}}}
	intent := Reserve(m, "accepted")
	m.BootSetting.Option.Media.MediaID = "later"
	if intent.Option.Media.MediaID != "first" {
		t.Fatal("future selection changed reserved attachment")
	}
}

func TestDefaultBootIsNotAnOverride(t *testing.T) {
	intent := Reserve(domain.Machine{}, "accepted")
	if intent.Option.Source != domain.BootDisk || intent.SettingID != "" {
		t.Fatalf("default = %#v", intent)
	}
}

func TestDeviceBootMediaRequiresImmutableIdentityAndOnceLifetime(t *testing.T) {
	selection := domain.MediaBootSelection{MediaID: "media", OwnerDevice: &domain.DeviceMediaOwner{DeviceID: "board", Port: "chip", BindingID: "binding", Epoch: "epoch"}, SizeBytes: 512, SHA256: strings.Repeat("a", 64)}
	setting := domain.BootSetting{ID: "selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: &selection}}
	if err := ValidateSetting(setting); err != nil {
		t.Fatal(err)
	}
	setting.Lifetime = domain.BootPersistent
	if err := ValidateSetting(setting); err == nil {
		t.Fatal("persistent device boot accepted")
	}
	setting.Lifetime = domain.BootOnce
	m := domain.Machine{BootSetting: &setting}
	intent := Reserve(m, "accepted")
	selection.MediaID = "later"
	selection.OwnerDevice.Epoch = "later-epoch"
	if intent.Option.Media.OwnerDevice.Epoch != "epoch" {
		t.Fatal("reservation retained mutable ownership pointer")
	}
	if intent.Option.Media.MediaID != "media" {
		t.Fatal("reservation retained mutable source pointer")
	}
	for _, id := range []string{"", ".", "..", "../escape", "a/b", "a\\b"} {
		invalid := *intent.Option.Media
		invalid.MediaID = id
		if err := ValidateMediaSelection(invalid); err == nil {
			t.Fatalf("unsafe identity accepted: %q", id)
		}
	}
}

func TestMediaBootSelectionRequiresExactlyOneOwner(t *testing.T) {
	for _, m := range []domain.MediaBootSelection{
		{MediaID: "media", SHA256: strings.Repeat("a", 64)},
		{MediaID: "media", SHA256: strings.Repeat("a", 64), BMCID: "bmc", SizeBytes: 512, OwnerDevice: &domain.DeviceMediaOwner{DeviceID: "board", Port: "chip", BindingID: "binding", Epoch: "epoch"}},
		{MediaID: "media", SHA256: strings.Repeat("a", 64), SizeBytes: 512, OwnerDevice: &domain.DeviceMediaOwner{DeviceID: "board"}},
	} {
		if err := ValidateMediaSelection(m); err == nil {
			t.Fatalf("invalid owner accepted: %+v", m)
		}
	}
}
