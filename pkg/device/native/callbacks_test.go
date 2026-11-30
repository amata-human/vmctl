// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type callbackProbe struct {
	active   atomic.Int32
	overlaps atomic.Int32
	calls    int
}

func (m *callbackProbe) touch() {
	if m.active.Add(1) != 1 {
		m.overlaps.Add(1)
	}
	runtime.Gosched()
	m.calls++
	m.active.Add(-1)
}
func (m *callbackProbe) Read(uint32, uint64, uint32) uint64                 { m.touch(); return 0 }
func (m *callbackProbe) Write(uint32, uint64, uint64, uint32)               { m.touch() }
func (m *callbackProbe) Reset()                                             { m.touch() }
func (m *callbackProbe) IRQ() bool                                          { m.touch(); return false }
func (m *callbackProbe) MSIXPending() uint64                                { m.touch(); return 7 }
func (m *callbackProbe) ReadPCIVPD(uint32) uint32                           { m.touch(); return 0 }
func (m *callbackProbe) ReadPCIVendor(uint64, uint32) uint64                { m.touch(); return 0 }
func (m *callbackProbe) WritePCIVendor(uint64, uint64, uint32)              { m.touch() }
func (m *callbackProbe) Ready() bool                                        { m.touch(); return true }
func (m *callbackProbe) VFCapacity() uint16                                 { m.touch(); return 1 }
func (m *callbackProbe) OpenVF(uint16, device.Memory) (device.Model, error) { return m, nil }

func TestABICallbacksSerializeAcrossPFAndVF(t *testing.T) {
	model := &callbackProbe{}
	parent := &deviceInstance{Instance: &devicecore.Instance{Model: model}, memory: &dmaAccess{}}
	child, err := openVF(parent, 0, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	pf := opened(parent, nil, nil, 0)
	vf := opened(child, nil, nil, 0)
	defer VMDeviceClose(pf)
	defer VMDeviceClose(vf)
	actions := []func(){
		func() { VMDeviceRead(pf, 0, 0, 4) },
		func() { VMDeviceWrite(vf, 1, 0, 1, 4) },
		func() { VMDeviceReset(pf) },
		func() { VMDeviceIRQ(vf) },
		func() { VMDeviceMSIXPending(pf) },
		// Exercise the single-word fallback without recursively taking the guard.
		func() {
			if VMDeviceMSIXPendingWord(vf, 0) != 7 {
				t.Error("pending bits lost")
			}
		},
		func() { VMDeviceReadPCIVPD(pf, 0) },
		func() { VMDeviceReadPCIVendor(vf, 0, 4) },
		func() { VMDeviceWritePCIVendor(pf, 0, 1, 4) },
		func() { VMDeviceReady(vf) },
		func() { VMDeviceVFCapacity(pf) },
	}
	var workers sync.WaitGroup
	for _, action := range actions {
		workers.Go(func() {
			for range 100 {
				action()
			}
		})
	}
	workers.Wait()
	if model.overlaps.Load() != 0 || model.calls != len(actions)*100 {
		t.Fatalf("callbacks overlapped: overlaps=%d calls=%d", model.overlaps.Load(), model.calls)
	}
}
