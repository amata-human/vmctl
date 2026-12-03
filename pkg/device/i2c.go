// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package device

// I2CTarget identifies a target on a board's numbered I2C bus.
type I2CTarget struct {
	Bus     uint8 `json:"bus"`
	Address uint8 `json:"address"`
}

// I2CHandler receives synchronous bus transactions. Start is invoked again for
// a repeated START without an intervening Stop. Start and Write return true to ACK.
// Read returns the next byte. NACK signals that the controller declined another byte.
type I2CHandler interface {
	Start(read bool) bool
	Write(value byte) bool
	Read() byte
	NACK()
	Stop()
}

// I2CResponder optionally supplies one controller write after a target STOP.
// Return an empty payload when the completed transaction needs no reply.
// The address is seven-bit and payloads are limited to 255 bytes.
type I2CResponder interface {
	I2CReply() (address uint8, payload []byte)
}
