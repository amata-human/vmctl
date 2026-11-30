// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDiskModelResolutionAndLegacyDrift(t *testing.T) {
	for _, model := range []string{"", "virtio-blk-pci", "nvme"} {
		spec, err := Resolve(Input{Name: "dpu", Overrides: Overrides{Disk: domain.DiskAttachment{Controller: model}, Source: SourceStack}})
		if err != nil || spec.Disk.Controller != model {
			t.Fatalf("resolve %q = %#v, %v", model, spec, err)
		}
		if model != "" && spec.Provenance.Fields[FieldDiskController] != SourceStack {
			t.Fatal("disk model provenance lost")
		}
	}
	spec := ResolvedMachineSpec{Disk: domain.DiskAttachment{Controller: "virtio-blk-pci"}}
	if differences := MachineDifferences(spec, domain.Machine{}); len(differences) != 0 {
		t.Fatalf("legacy default needs recreation: %v", differences)
	}
	spec.Disk.Controller = "nvme"
	if field, changed := FirstMachineDifference(spec, domain.Machine{}); !changed || field != FieldDiskController {
		t.Fatalf("NVMe change = %q/%t", field, changed)
	}
	_, err := Resolve(Input{Name: "dpu", Overrides: Overrides{Disk: domain.DiskAttachment{Controller: "nvme,drive=other"}}})
	want := "disk attachment controller is not supported\n  machine: dpu\n  attachment: primary disk\n  received controller: nvme,drive=other\n  supported controllers: virtio-blk-pci, nvme"
	if err == nil || err.Error() != want {
		t.Fatalf("invalid model error = %v, want %s", err, want)
	}
}
