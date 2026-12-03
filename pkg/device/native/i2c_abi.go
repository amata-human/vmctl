// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package native

// #include <stdint.h>
import "C"

import (
	"github.com/NVIDIA/vmctl/pkg/device"
	"unsafe"
)

// VMDeviceI2CTransfer1 uses stable opcodes independent of the QEMU event enum.
// Start/write return zero for ACK, one for NACK. Read returns an unsigned byte.
//
//export VMDeviceI2CTransfer1
func VMDeviceI2CTransfer1(handle C.uint64_t, operation C.uint32_t, value C.uint8_t) C.uint32_t {
	i := instance(handle)
	i.callbackMu.Lock()
	defer i.callbackMu.Unlock()
	model, ok := i.Model.(*attachedModel)
	if !ok || model.i2c == nil {
		return 1
	}
	switch operation {
	case 0, 1:
		if !model.i2c.Start(operation == 1) {
			return 1
		}
	case 2:
		if !model.i2c.Write(byte(value)) {
			return 1
		}
	case 3:
		return C.uint32_t(model.i2c.Read())
	case 4:
		model.i2c.NACK()
	case 5:
		model.i2c.Stop()
	default:
		return 1
	}
	return 0
}

//export VMDeviceI2CReply1
func VMDeviceI2CReply1(handle C.uint64_t, address *C.uint8_t, buffer *C.uint8_t, capacity C.uint32_t) C.uint32_t {
	i := instance(handle)
	i.callbackMu.Lock()
	defer i.callbackMu.Unlock()
	model, ok := i.Model.(*attachedModel)
	if !ok || address == nil || buffer == nil {
		return 0
	}
	responder, ok := model.i2c.(device.I2CResponder)
	if !ok {
		return 0
	}
	dest, data := responder.I2CReply()
	length := len(data)
	if dest > 127 || length > 255 {
		return 0
	}
	size := uint32(length)
	if size > uint32(capacity) {
		return 0
	}
	*address = C.uint8_t(dest)
	copy(unsafe.Slice((*byte)(unsafe.Pointer(buffer)), length), data)
	return C.uint32_t(size)
}
