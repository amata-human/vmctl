// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"encoding/binary"
	"sync"
	"unsafe"
)

// BARMemory is a zero-initialized, little-endian read aperture. Guest writes
// still invoke the BAR's write callback; they never modify this memory directly.
// Use Register32 during setup to declare device-written registers. Undeclared
// bytes read as zero. Frontends without the optional mapping ABI use the same
// contents through ordinary read callbacks.
//
// Mappings are volatile: the device's reset callback owns resetting registers.
// Guest reads of separate registers are not an atomic snapshot.
type BARMemory struct {
	mu     sync.Mutex
	bar    uint32
	offset uint64
	data   []byte
	mapped []byte // QEMU-owned memory, revoked before frontend destruction
	closed bool
}

// BARReadMemory overlays part of an already declared BAR for reads. Both offset
// and size must be 4 KiB aligned. Unsupported host page sizes retain callback
// reads. The existing BAR write callback receives the original BAR offset.
func (s *Setup) BARReadMemory(bar uint32, offset, size uint64) (*BARMemory, error) {
	if err := s.mutable(); err != nil {
		return nil, err
	}
	if int(bar) >= len(s.regions) || size == 0 || size > 1<<30 || offset%4096 != 0 || size%4096 != 0 || offset > s.layout.BARs[bar] || size > s.layout.BARs[bar]-offset {
		return nil, setupError("device BAR read memory requires a 4 KiB aligned range inside a declared BAR")
	}
	for _, m := range s.barMemory {
		if m.bar == bar && offset < m.offset+uint64(len(m.data)) && m.offset < offset+size {
			return nil, setupError("device BAR read memory ranges must not overlap")
		}
	}
	m := &BARMemory{bar: bar, offset: offset, data: make([]byte, int(size))}
	s.barMemory = append(s.barMemory, m)
	return m, nil
}

// BARRegister32 is a naturally aligned register in a read aperture. Stores are
// atomic with respect to guest aligned 32-bit reads. Close revokes future stores.
type BARRegister32 struct {
	memory *BARMemory
	offset uint64
}

// Register32 validates an offset once and initializes its register. Register
// declarations must be made during setup, before callbacks can run.
func (m *BARMemory) Register32(offset uint64, initial uint32) (*BARRegister32, error) {
	if offset%4 != 0 || offset >= uint64(len(m.data)) || uint64(len(m.data))-offset < 4 {
		return nil, setupError("device BAR register requires an aligned 32-bit offset inside its read memory")
	}
	r := &BARRegister32{memory: m, offset: offset}
	r.Store(initial)
	return r, nil
}

func (r *BARRegister32) Store(value uint32) {
	m := r.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	binary.LittleEndian.PutUint32(m.data[r.offset:], value)
	if m.mapped != nil {
		storeBAR32(unsafe.Pointer(&m.mapped[r.offset]), value) // #nosec G103 -- Register32 validates alignment and bounds; the mutex protects the borrowed mapping lifetime.
	}
}

func (m *BARMemory) read(offset uint64, size uint32) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var value uint64
	for i := uint32(0); i < size; i++ {
		value |= uint64(m.data[offset+uint64(i)]) << (8 * i)
	}
	return value
}

func (m *BARMemory) bind(pointer unsafe.Pointer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.mapped = unsafe.Slice((*byte)(pointer), len(m.data)) // #nosec G103 -- The frontend ABI supplies RAM of the advertised mapping size, valid until Close revokes stores.
	copy(m.mapped, m.data)
}

func (m *BARMemory) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.mapped = nil
}
