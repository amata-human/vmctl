// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func checkpointSRIOVFixture(t *testing.T, starts *int) *attachedModel {
	t.Helper()
	configure := func(s *Setup, id uint16) error {
		if err := s.EnableDMA(); err != nil {
			return err
		}
		if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: id}); err != nil {
			return err
		}
		if err := s.BAR(4096, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
			return err
		}
		if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
			return err
		}
		if err := s.OnReset(func() {}); err != nil {
			return err
		}
		return s.Checkpoint(&checkpointProbe{})
	}
	pf, err := configureDMA("host", metadataPeers{}, func(s *Setup) error {
		if err := configure(s, 2); err != nil {
			return err
		}
		if err := s.SRIOV(2, 3, func(vf *Setup, _ uint16) error {
			if err := configure(vf, 3); err != nil {
				return err
			}
			if err := vf.OnAttach(func() error { *starts++; return nil }); err != nil {
				return err
			}
			return vf.Attach()
		}); err != nil {
			return err
		}
		return s.Attach()
	}, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pf.Close(); err != nil {
			t.Error(err)
		}
	})
	if !pf.Ready() {
		t.Fatal("PF not ready")
	}
	return pf
}

func TestFrozenPFRejectsOrdinaryVFOpen(t *testing.T) {
	starts := 0
	pf := checkpointSRIOVFixture(t, &starts)
	if err := pf.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := pf.OpenVF(0, &testDMA{}); err == nil {
		t.Fatal("frozen PF started a VF through the ordinary factory")
	}
	if starts != 0 {
		t.Fatal("VF worker started while its PF was frozen")
	}
}

func TestCheckpointRestoresVFWithFreshDMAAndDeferredAttach(t *testing.T) {
	starts := 0
	pf := checkpointSRIOVFixture(t, &starts)
	childModel, err := pf.OpenVF(1, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	child := childModel.(*attachedModel)
	child.checkpointer.(*checkpointProbe).value = 73
	if err := child.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pf.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	pfState, err := pf.Serialize()
	if err != nil {
		t.Fatal(err)
	}
	vfState, err := child.Serialize()
	if err != nil {
		t.Fatal(err)
	}
	freshStarts := 0
	fresh := checkpointSRIOVFixture(t, &freshStarts)
	if _, err := fresh.openVFEventsMode(1, &testDMA{}, nil, true); err == nil {
		t.Fatal("frozen factory accepted a running PF")
	}
	if err := fresh.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := fresh.Deserialize(pfState); err != nil {
		t.Fatal(err)
	}
	dma := &testDMA{}
	restoredModel, err := fresh.openVFEventsMode(1, dma, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	restored := restoredModel.(*attachedModel)
	if freshStarts != 0 || !restored.gated || !restored.frozen || !restored.attachPending {
		t.Fatal("restore cold-started VF workers")
	}
	if restored.parent != fresh || restored.dma.backend != dma {
		t.Fatal("restored VF reused parent or source DMA")
	}
	if err := restored.Deserialize(vfState); err != nil {
		t.Fatal(err)
	}
	if restored.checkpointer.(*checkpointProbe).value != 73 || freshStarts != 0 {
		t.Fatal("VF state or deferred attachment lost")
	}
	if _, err := fresh.openVFEventsMode(1, &testDMA{}, nil, true); err == nil {
		t.Fatal("duplicate restored VF")
	}
	if err := fresh.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := restored.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := restored.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if freshStarts != 1 || restored.gated {
		t.Fatal("VF did not attach exactly once on resume")
	}
}

func TestFrozenVFWithoutEventNotifierResumes(t *testing.T) {
	starts := 0
	pf := checkpointSRIOVFixture(t, &starts)
	if err := pf.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	parent := &deviceInstance{Instance: &devicecore.Instance{Model: pf}, memory: &dmaAccess{backend: &testDMA{}}}
	child, err := openVFEventsMode(parent, 0, &testDMA{}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := child.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := child.Model.(*attachedModel).Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatal("restored VF did not attach")
	}
}
