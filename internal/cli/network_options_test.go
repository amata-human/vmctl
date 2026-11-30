// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestCreatePersistsOrderedMultiNICConfiguration(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	stateDir := t.TempDir()
	c.Store = state.MustNew(stateDir)
	c.Reconciler = nil
	for _, network := range []domain.Network{
		{ID: "admin-id", Name: "admin", Bridge: "vmbadmin", MTU: 1500, CreatedAt: time.Now()},
		{ID: "data-id", Name: "dataplane", Bridge: "vmbdata", MTU: 1400, CreatedAt: time.Now()},
	} {
		if err := c.Store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	code := c.Run(t.Context(), []string{
		"create", "--name", "node", "--ip", "dataplane:10.81.0.11/24",
		"--network", "admin", "--ip", "admin:10.80.0.11/24", "--network", "dataplane",
	})

	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	machine, err := state.MustNew(stateDir).Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if len(machine.NICs) != 2 || machine.NICs[0].NetworkName != "admin" || machine.NICs[1].NetworkName != "dataplane" {
		t.Fatalf("NICs = %#v", machine.NICs)
	}
	if machine.NICs[0].IP != "10.80.0.11/24" || machine.NICs[1].IP != "10.81.0.11/24" {
		t.Fatalf("NIC IPs = %#v", machine.NICs)
	}
	if machine.NICs[0].MAC == machine.NICs[1].MAC {
		t.Fatalf("NIC MACs are not distinct: %#v", machine.NICs)
	}
}
