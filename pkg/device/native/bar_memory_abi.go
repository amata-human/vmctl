// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

/*
#include <stdint.h>
#include <endian.h>
static void vm_bar_store32(void *p, uint32_t value) {
 __atomic_store_n((uint32_t *)p, htole32(value), __ATOMIC_RELEASE);
}
*/
import "C"
import "unsafe"

func storeBAR32(pointer unsafe.Pointer, value uint32) { C.vm_bar_store32(pointer, C.uint32_t(value)) }

// VMDeviceBARMemory is an optional ABI 2 extension. Query one mapping at a time;
// zero signals end of list. The caller supplies valid nonnull output pointers.
//
//export VMDeviceBARMemory
func VMDeviceBARMemory(handle C.uint64_t, index C.uint32_t, bar *C.uint32_t, offset *C.uint64_t, size *C.uint64_t) C.uint32_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	m, ok := i.Model.(*attachedModel)
	if !ok || uint64(index) >= uint64(len(m.barMemory)) {
		return 0
	}
	memory := m.barMemory[index]
	*bar = C.uint32_t(memory.bar)
	*offset = C.uint64_t(memory.offset)
	*size = C.uint64_t(len(memory.data))
	return 1
}

// VMDeviceBindBARMemory borrows frontend-owned RAM until VMDeviceClose returns.
// The frontend must not expose guest reads until binding returns. No Go pointer
// escapes into C. Closing the model revokes every register writer before RAM is
// destroyed. Binding occurs exactly once per queried mapping during realization.
//
//export VMDeviceBindBARMemory
func VMDeviceBindBARMemory(handle C.uint64_t, index C.uint32_t, pointer unsafe.Pointer) {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	m, ok := i.Model.(*attachedModel)
	if ok && pointer != nil && uint64(index) < uint64(len(m.barMemory)) {
		m.barMemory[index].bind(pointer)
	}
}
