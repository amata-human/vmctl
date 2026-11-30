// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package native supplies the vmctl-owned C ABI for native device libraries.
package native

/*
#include <stdint.h>

typedef uint32_t (*vm_device_dma_fn)(uintptr_t, uint64_t, void *, uint32_t, uint32_t);
typedef void (*vm_device_notify_fn)(uintptr_t);
static void vm_device_notify_call(vm_device_notify_fn notify, uintptr_t opaque) {
    notify(opaque);
}
static uint32_t vm_device_dma_call(vm_device_dma_fn transfer, uintptr_t opaque,
                                 uint64_t address, void *buffer, uint32_t length,
                                 uint32_t write) {
    return transfer(opaque, address, buffer, length, write);
}
*/
import "C"

import (
	"log"
	"runtime/cgo"
	"unsafe"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

//export VMDeviceABI
func VMDeviceABI() C.uint32_t { return 2 }

// VMDeviceSerializedCallbacks advertises PF-family serialization to frontends.
// The frontend still owns callback lifetime and QEMU DMA/interrupt safety.
//
//export VMDeviceSerializedCallbacks
func VMDeviceSerializedCallbacks() C.uint32_t { return 1 }

//export VMDeviceOpen
func VMDeviceOpen(path *C.char, message *C.char, capacity C.uint32_t) C.uint64_t {
	instance, err := open(C.GoString(path))
	return opened(instance, err, message, capacity)
}

// VMDeviceOpenDMA extends ABI 2 without changing the register callback ABI.
// The frontend owns opaque and must reject transfers outside the originating
// instance's dispatched callbacks, including calls from other threads.
//
//export VMDeviceOpenDMA
func VMDeviceOpenDMA(path *C.char, transfer C.vm_device_dma_fn, opaque C.uintptr_t, message *C.char, capacity C.uint32_t) C.uint64_t {
	var memory device.Memory
	if transfer != nil {
		memory = nativeDMA{transfer: transfer, opaque: opaque}
	}
	i, err := openDMA(C.GoString(path), memory)
	return opened(i, err, message, capacity)
}

// VMDeviceOpenEvents supplies an asynchronous scheduling callback. It may be
// called from workers, so it must only schedule frontend work, never run it.
// Close revokes and joins users of this callback before returning to QEMU.
//
//export VMDeviceOpenEvents
func VMDeviceOpenEvents(path *C.char, transfer C.vm_device_dma_fn, notify C.vm_device_notify_fn, opaque C.uintptr_t, message *C.char, capacity C.uint32_t) C.uint64_t {
	var memory device.Memory
	if transfer != nil {
		memory = nativeDMA{transfer: transfer, opaque: opaque}
	}
	var signal func()
	if notify != nil {
		signal = func() { C.vm_device_notify_call(notify, opaque) }
	}
	i, err := openEvents(C.GoString(path), memory, signal)
	return opened(i, err, message, capacity)
}

//export VMDeviceOpenFrozen
func VMDeviceOpenFrozen(path *C.char, transfer C.vm_device_dma_fn, notify C.vm_device_notify_fn, opaque C.uintptr_t, message *C.char, capacity C.uint32_t) C.uint64_t {
	var memory device.Memory
	if transfer != nil {
		memory = nativeDMA{transfer: transfer, opaque: opaque}
	}
	var signal func()
	if notify != nil {
		signal = func() { C.vm_device_notify_call(notify, opaque) }
	}
	i, err := openEventsMode(C.GoString(path), memory, signal, true)
	return opened(i, err, message, capacity)
}

//export VMDeviceHandleEvents
func VMDeviceHandleEvents(handle C.uint64_t, message *C.char, capacity C.uint32_t) C.uint32_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if err := i.HandleEvents(); err != nil {
		writeMessage(err, message, capacity)
		return 1
	}
	return 0
}

func writeMessage(err error, message *C.char, capacity C.uint32_t) {
	if capacity > 0 {
		buffer := unsafe.Slice((*byte)(unsafe.Pointer(message)), int(capacity))
		n := copy(buffer[:len(buffer)-1], err.Error())
		buffer[n] = 0
	}
}

func opened(instance *deviceInstance, err error, message *C.char, capacity C.uint32_t) C.uint64_t {
	if err != nil {
		writeMessage(err, message, capacity)
		return 0
	}
	return C.uint64_t(cgo.NewHandle(instance))
}

func instance(handle C.uint64_t) *deviceInstance {
	return cgo.Handle(handle).Value().(*deviceInstance)
}

type nativeDMA struct {
	transfer C.vm_device_dma_fn
	opaque   C.uintptr_t
}

func (d nativeDMA) copy(address uint64, data []byte, write C.uint32_t) error {
	length := uint64(len(data))
	if length > device.MaxDMATransfer {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device DMA transfer exceeds its size or address limit"}
	}
	size := uint32(length)
	var buffer unsafe.Pointer
	if len(data) != 0 {
		buffer = unsafe.Pointer(&data[0])
	}
	// C borrows the byte buffer only for the synchronous call and never retains
	// Go memory. Bound length here before narrowing it for the C ABI.
	status := C.vm_device_dma_call(d.transfer, d.opaque, C.uint64_t(address), buffer, C.uint32_t(size), write)
	if status == 2 {
		return dmaError(ErrDMAUnavailable)
	}
	if status != 0 {
		return dmaError(&DMAFault{Status: uint32(status)})
	}
	return nil
}

func (d nativeDMA) Read(address uint64, data []byte) error  { return d.copy(address, data, 0) }
func (d nativeDMA) Write(address uint64, data []byte) error { return d.copy(address, data, 1) }

//export VMDeviceRead
func VMDeviceRead(handle C.uint64_t, bar C.uint32_t, offset C.uint64_t, size C.uint32_t) C.uint64_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	return C.uint64_t(i.Read(uint32(bar), uint64(offset), uint32(size)))
}

//export VMDeviceWrite
func VMDeviceWrite(handle C.uint64_t, bar C.uint32_t, offset, value C.uint64_t, size C.uint32_t) {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	i.Write(uint32(bar), uint64(offset), uint64(value), uint32(size))
}

// VMDeviceReadMSIX combines a BAR read and synchronous MSI-X inspection
// in one C/Go crossing and one PF-family critical section (optional ABI 2).
// The frontend calls these only when MSI-X is enabled, with at most 32 words
// (PCI's 2048-vector limit), while it still owns interrupt delivery.
//
//export VMDeviceReadMSIX
func VMDeviceReadMSIX(handle C.uint64_t, bar C.uint32_t, offset C.uint64_t, size C.uint32_t, pending *C.uint64_t, words C.uint32_t) C.uint64_t {
	return C.uint64_t(instance(handle).readMSIX(uint32(bar), uint64(offset), uint32(size), msixOutput(pending, words)))
}

//export VMDeviceWriteMSIX
func VMDeviceWriteMSIX(handle C.uint64_t, bar C.uint32_t, offset, value C.uint64_t, size C.uint32_t, pending *C.uint64_t, words C.uint32_t) {
	instance(handle).writeMSIX(uint32(bar), uint64(offset), uint64(value), uint32(size), msixOutput(pending, words))
}

func msixOutput(pending *C.uint64_t, words C.uint32_t) []uint64 {
	if pending == nil || words == 0 || words > 32 {
		return nil
	}
	return unsafe.Slice((*uint64)(unsafe.Pointer(pending)), int(words))
}

//export VMDeviceReset
func VMDeviceReset(handle C.uint64_t) {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	i.Reset()
}

//export VMDeviceIRQ
func VMDeviceIRQ(handle C.uint64_t) C.uint32_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if i.IRQ() {
		return 1
	}
	return 0
}

//export VMDeviceClose
func VMDeviceClose(handle C.uint64_t) {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if err := i.Close(); err != nil {
		log.Printf("vmctl device shutdown: %v", err)
	}
	cgo.Handle(handle).Delete()
}

// VMDeviceMSIXPending is an optional ABI 2 extension, loaded only for devices
// that declare MSI-X. QEMU owns interrupt masking and pending-bit delivery.
//
//export VMDeviceMSIXPending
func VMDeviceMSIXPending(handle C.uint64_t) C.uint64_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if model, ok := i.Model.(device.MSIXModel); ok {
		return C.uint64_t(model.MSIXPending())
	}
	return 0
}

// VMDeviceMSIXPendingWord is an optional ABI 2 extension for more than 64 vectors.
//
//export VMDeviceMSIXPendingWord
func VMDeviceMSIXPendingWord(handle C.uint64_t, word C.uint32_t) C.uint64_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if model, ok := i.Model.(device.MSIXWordModel); ok {
		return C.uint64_t(model.MSIXPendingWord(uint32(word)))
	}
	if word == 0 {
		if model, ok := i.Model.(device.MSIXModel); ok {
			return C.uint64_t(model.MSIXPending())
		}
	}
	return 0
}

// VMDeviceReadPCIVPD is an optional ABI 2 extension for read-only PCI VPD.
//
//export VMDeviceReadPCIVPD
func VMDeviceReadPCIVPD(handle C.uint64_t, offset C.uint32_t) C.uint32_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if model, ok := i.Model.(device.PCIVPDModel); ok {
		return C.uint32_t(model.ReadPCIVPD(uint32(offset)))
	}
	return ^C.uint32_t(0)
}

//export VMDeviceReadPCIROM
func VMDeviceReadPCIROM(handle C.uint64_t, offset C.uint64_t, size C.uint32_t) C.uint64_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	if model, ok := i.Model.(device.PCIROMModel); ok {
		return C.uint64_t(model.ReadPCIROM(uint64(offset), uint32(size)))
	}
	return ^C.uint64_t(0)
}

//export VMDeviceReadPCIVendor
func VMDeviceReadPCIVendor(handle C.uint64_t, offset C.uint64_t, size C.uint32_t) C.uint64_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if model, ok := i.Model.(device.PCIVendorModel); ok {
		return C.uint64_t(model.ReadPCIVendor(uint64(offset), uint32(size)))
	}
	return 0
}

//export VMDeviceWritePCIVendor
func VMDeviceWritePCIVendor(handle C.uint64_t, offset, value C.uint64_t, size C.uint32_t) {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if model, ok := i.Model.(device.PCIVendorModel); ok {
		model.WritePCIVendor(uint64(offset), uint64(value), uint32(size))
	}
}

// VMDeviceOpenVF is an optional ABI 2 extension. The child borrows its parent's
// transport, so closing a VF never disconnects its siblings or physical function.
//
//export VMDeviceOpenVF
func VMDeviceOpenVF(parent C.uint64_t, index C.uint16_t, transfer C.vm_device_dma_fn, opaque C.uintptr_t, message *C.char, capacity C.uint32_t) C.uint64_t {
	i := instance(parent)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	var memory device.Memory
	if transfer != nil {
		memory = nativeDMA{transfer: transfer, opaque: opaque}
	}
	child, err := openVF(i, uint16(index), memory)
	return opened(child, err, message, capacity)
}

//export VMDeviceOpenVFEvents
func VMDeviceOpenVFEvents(parent C.uint64_t, index C.uint16_t, transfer C.vm_device_dma_fn, notify C.vm_device_notify_fn, opaque C.uintptr_t, message *C.char, capacity C.uint32_t) C.uint64_t {
	i := instance(parent)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	var memory device.Memory
	if transfer != nil {
		memory = nativeDMA{transfer: transfer, opaque: opaque}
	}
	var signal func()
	if notify != nil {
		signal = func() { C.vm_device_notify_call(notify, opaque) }
	}
	child, err := openVFEvents(i, uint16(index), memory, signal)
	return opened(child, err, message, capacity)
}

// VMDeviceOpenVFFrozen is an optional ABI 2 checkpoint extension. The PF must
// already have loaded its state; the child starts gated with workers deferred.
//
//export VMDeviceOpenVFFrozen
func VMDeviceOpenVFFrozen(parent C.uint64_t, index C.uint16_t, transfer C.vm_device_dma_fn, notify C.vm_device_notify_fn, opaque C.uintptr_t, message *C.char, capacity C.uint32_t) C.uint64_t {
	i := instance(parent)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	var memory device.Memory
	if transfer != nil {
		memory = nativeDMA{transfer: transfer, opaque: opaque}
	}
	var signal func()
	if notify != nil {
		signal = func() { C.vm_device_notify_call(notify, opaque) }
	}
	child, err := openVFEventsMode(i, uint16(index), memory, signal, true)
	return opened(child, err, message, capacity)
}

//export VMDeviceReady
func VMDeviceReady(handle C.uint64_t) C.uint32_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if m, ok := i.Model.(device.ReadyModel); ok && !m.Ready() {
		return 0
	}
	return 1
}

//export VMDeviceVFCapacity
func VMDeviceVFCapacity(handle C.uint64_t) C.uint16_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()

	if m, ok := i.Model.(device.VFCapacityModel); ok {
		return C.uint16_t(m.VFCapacity())
	}
	return 0
}
