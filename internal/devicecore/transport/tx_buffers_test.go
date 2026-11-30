// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package transport

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"sync"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func reusableTestLink(capacity int) *Link {
	return &Link{connected: true, tx: make(chan []byte, capacity), txBuffers: make(chan []byte, capacity), changes: &notifications{}}
}

func TestTXBufferOwnershipAndWriteRelease(t *testing.T) {
	l := reusableTestLink(2)
	first := bytes.Repeat([]byte{0x11}, 1514)
	second := bytes.Repeat([]byte{0x22}, 60)
	if l.TrySend(first) != device.SendQueued || l.TrySend(second) != device.SendQueued {
		t.Fatal("admission failed")
	}
	clear(first)
	clear(second)
	if l.TrySend([]byte("overflow")) != device.SendFull || len(l.txBuffers) != 0 {
		t.Fatal("full queue borrowed live storage")
	}
	wire := l.prepareTX(nil, <-l.tx)
	tail := l.prepareTX(nil, <-l.tx)
	wire = append(wire, tail...)
	if len(l.txBuffers) != 2 {
		t.Fatal("writer did not release owned storage")
	}
	saved := bytes.Clone(wire)
	for range 2 {
		if l.TrySend(bytes.Repeat([]byte{0x33}, 1514)) != device.SendQueued {
			t.Fatal("reuse admission")
		}
	}
	if !bytes.Equal(wire, saved) {
		t.Fatal("reuse corrupted write buffer")
	}
	if binary.BigEndian.Uint32(wire) != 1514 || !bytes.Equal(wire[4:1518], bytes.Repeat([]byte{0x11}, 1514)) || binary.BigEndian.Uint32(wire[1518:]) != 60 || !bytes.Equal(wire[1522:], bytes.Repeat([]byte{0x22}, 60)) {
		t.Fatal("message order or caller ownership lost")
	}
	l.discardTX()
	if len(l.tx) != 0 || len(l.txBuffers) != 2 {
		t.Fatal("disconnect discard did not reclaim queued storage")
	}
	l.discardTX()
	if len(l.txBuffers) != 2 {
		t.Fatal("duplicate release")
	}
	l.connected = false
	if l.TrySend([]byte("closed")) != device.SendDisconnected {
		t.Fatal("disconnected send accepted")
	}
	if l.TrySend(nil) != device.SendInvalid {
		t.Fatal("invalid send accepted")
	}
}

func TestTXBufferSteadyStateAllocations(t *testing.T) {
	l := reusableTestLink(2)
	frame := make([]byte, 1514)
	wire := make([]byte, 0, 1600)
	send := func() {
		if l.TrySend(frame) != device.SendQueued {
			panic("admission")
		}
		wire = l.prepareTX(wire, <-l.tx)
	}
	send()
	if a := testing.AllocsPerRun(1000, send); a != 0 {
		t.Fatalf("owned send buffer allocates %g times", a)
	}
	l.TrySend(frame)
	l.TrySend(frame)
	if a := testing.AllocsPerRun(1000, func() { l.TrySend(frame) }); a != 0 {
		t.Fatalf("full queue allocates %g times", a)
	}
}

func TestTXBufferConcurrentReuse(t *testing.T) {
	l := reusableTestLink(4)
	const count = 2000
	var wg sync.WaitGroup
	wg.Go(func() {
		wire := make([]byte, 0, 1600)
		for i := 0; i < count; i++ {
			wire = l.prepareTX(wire, <-l.tx)
			if len(wire) != 1518 || binary.LittleEndian.Uint64(wire[4:]) != uint64(i) {
				t.Errorf("corrupt concurrent message %d", i)
			}
		}
	})
	frame := make([]byte, 1514)
	for i := 0; i < count; i++ {
		binary.LittleEndian.PutUint64(frame, uint64(i))
		for l.TrySend(frame) != device.SendQueued {
			runtime.Gosched()
		}
	}
	wg.Wait()
}
