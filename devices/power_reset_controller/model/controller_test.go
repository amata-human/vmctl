// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package model

import (
	"context"
	"errors"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

type powerFunc func(context.Context) error

func (f powerFunc) EnsureOn(ctx context.Context) error { return f(ctx) }

func TestHostActivationAndResetEnsureChipOn(t *testing.T) {
	on := false
	calls := 0
	c := Controller{Chip: powerFunc(func(context.Context) error { on = true; calls++; return nil })}
	if err := c.HostEvent(t.Context(), device.HostPowerOn); err != nil {
		t.Fatal(err)
	}
	if !on || calls != 1 {
		t.Fatal("activation did not turn on chip")
	}
	// Deliberate chip shutdown persists until a new host event.
	on = false
	if err := c.HostEvent(t.Context(), device.HostReset); err != nil {
		t.Fatal(err)
	}
	if !on || calls != 2 {
		t.Fatal("host reset did not turn on chip")
	}
}

func TestPolicyReturnsPowerFailureAndCancellation(t *testing.T) {
	failed := errors.New("chip power failed")
	calls := 0
	c := Controller{Chip: powerFunc(func(context.Context) error { calls++; return failed })}
	if err := c.HostEvent(t.Context(), device.HostReset); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.HostEvent(ctx, device.HostReset); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("canceled event powered the chip")
	}
}

func TestPolicyDiagnostics(t *testing.T) {
	err := (Controller{}).HostEvent(t.Context(), device.HostReset)
	if err == nil || err.Error() != "power controller requires a chip power handle" {
		t.Fatal(err)
	}
	c := Controller{Chip: powerFunc(func(context.Context) error { t.Fatal("unexpected power request"); return nil })}
	err = c.HostEvent(t.Context(), "pci_reset")
	if err == nil || err.Error() != "power controller received an unsupported host event" {
		t.Fatal(err)
	}
}
