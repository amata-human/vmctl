// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import (
	"slices"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestResolveDefaultBootOrderOwnershipAndDrift(t *testing.T) {
	order := []string{domain.BootNetwork, domain.BootDisk}
	spec, err := Resolve(Input{Name: "host", Source: SourceStack, Overrides: Overrides{BootOrder: order, Source: SourceStack}})
	if err != nil {
		t.Fatal(err)
	}
	order[0] = domain.BootDisk
	if spec.BootOrder[0] != domain.BootNetwork || spec.Provenance.Fields[FieldBootOrder] != SourceStack {
		t.Fatalf("spec=%+v", spec)
	}
	if !slices.Contains(MachineDifferences(spec, domain.Machine{}), FieldBootOrder) {
		t.Fatal("missing boot order drift")
	}
	if slices.Contains(MachineDifferences(spec, domain.Machine{BootOrder: spec.BootOrder}), FieldBootOrder) {
		t.Fatal("matching default reported as drift")
	}
	if _, err := Resolve(Input{Name: "host", Overrides: Overrides{BootOrder: []string{domain.BootNetwork}}}); err == nil {
		t.Fatal("invalid order resolved")
	}
}
