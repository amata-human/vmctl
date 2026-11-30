// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package native

import (
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"sync"
	"testing"
)

type fusedProbe struct {
	callbackProbe
	pending [4]uint64
}

func (m *fusedProbe) Read(uint32, uint64, uint32) uint64 {
	m.touch()
	m.pending = [4]uint64{1, 0, 0, 1 << 35}
	return 0x456
}
func (m *fusedProbe) Write(_ uint32, _ uint64, v uint64, _ uint32) {
	m.touch()
	m.pending = [4]uint64{v, 0, 0, 1 << 35}
}
func (m *fusedProbe) MSIXPendingWord(w uint32) uint64 {
	m.touch()
	v := m.pending[w]
	m.pending[w] = 0
	return v
}
func TestFusedMMIOCapturesInterruptsWithinFamilyGuard(t *testing.T) {
	m := &fusedProbe{}
	i := &deviceInstance{Instance: &devicecore.Instance{Model: m}, memory: &dmaAccess{}}
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Go(func() {
			for n := 0; n < 100; n++ {
				pending := make([]uint64, 4)
				if v := i.readMSIX(0, 0, 4, pending); v != 0x456 || pending[0] != 1 || pending[3] != 1<<35 {
					t.Errorf("read/IRQ snapshot lost: %#x %v", v, pending)
				}
				i.writeMSIX(0, 0, 2, 4, pending)
				if pending[0] != 2 || pending[1] != 0 || pending[3] != 1<<35 {
					t.Errorf("write/IRQ snapshot interleaved: %v", pending)
				}
			}
		})
	}
	wg.Wait()
	if m.overlaps.Load() != 0 || m.calls != 8*100*2*5 {
		t.Fatalf("guard failed: %d overlaps, %d calls", m.overlaps.Load(), m.calls)
	}
	if m.pending != [4]uint64{} {
		t.Fatal("interrupts replayed")
	}
}
func TestFusedMSIXSingleWordFallbackClearsOtherWords(t *testing.T) {
	m := &callbackProbe{}
	pending := []uint64{99, 99, 99, 99}
	collectMSIX(m, pending)
	if pending[0] != 7 || pending[1] != 0 || pending[2] != 0 || pending[3] != 0 || m.calls != 1 {
		t.Fatalf("fallback: %v, calls %d", pending, m.calls)
	}
}
