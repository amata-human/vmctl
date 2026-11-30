// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

// NetworkProvider is an optional VMD capability. Network is acquired once from
// OnAttach, after declaring UseNetwork. A nil result means no uplink was bound.
// The runtime owns its lifetime; the device never receives a host descriptor.
type NetworkProvider interface {
	Network(Notifier) (PacketNetwork, error)
}

// PacketNetwork transfers complete Ethernet frames through bounded queues.
// TryTransmit copies accepted frames; false applies backpressure. TryReceive
// transfers ownership to the caller. Neither operation blocks on network I/O.
// The notifier announces receive data, transmit capacity, and terminal errors.
// Consume Errors in the frontend event handler and return the error there.
type PacketNetwork interface {
	TryTransmit([]byte) bool
	TryReceive() ([]byte, bool)
	Errors() <-chan error
	// Reset discards queued frames; it does not recreate the uplink or clear errors.
	Reset()
}

// PacketTransmitter exposes admission outcomes without conflating congestion,
// disconnected peers, and invalid frames. Terminal I/O errors still travel on
// PacketNetwork.Errors. SendQueued means accepted locally, not delivered.
type PacketTransmitter interface {
	TransmitResult([]byte) SendResult
}

// PacketNetworkStatistics reports cumulative endpoint losses without reading
// guest memory. Counters survive Reset for the endpoint lifetime.
type PacketNetworkStatistics interface{ PacketStatistics() map[string]uint64 }
