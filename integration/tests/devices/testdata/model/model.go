// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package model is the acceptance fixtures' copy of the simple doorbell model;
// devices do not import one another.
package model

import (
	"fmt"

	"github.com/NVIDIA/vmctl/pkg/device"
)

const (
	Send    = 0x00
	Receive = 0x08
)

type Model struct {
	peers   device.Peers
	pending bool
	queued  uint64
}

func New(_ string, _ device.Host, peers device.Peers, _ device.VMD) (device.Model, error) {
	if peers == nil {
		return nil, fmt.Errorf("simple device requires a peer interface")
	}
	return &Model{peers: peers}, nil
}

func (m *Model) poll() {
	// Coalesce notifications into one level. Bound work on QEMU's main thread;
	// notifications still queued after this budget can reassert the interrupt.
	for range 256 {
		message, ok := m.peers.TryReceive()
		if !ok {
			return
		}
		if len(message.Data) == 1 && message.Data[0] == 1 {
			m.pending = true
		}
	}
}

func (m *Model) Read(bar uint32, offset uint64, size uint32) uint64 {
	if bar != 0 || size != 8 {
		return 0
	}
	switch offset {
	case Send:
		return m.queued
	case Receive:
		m.poll()
		if m.pending {
			m.pending = false
			return 1
		}
	}
	return 0
}

func (m *Model) Write(bar uint32, offset, _ uint64, size uint32) {
	if bar != 0 || offset != Send || size != 8 {
		return
	}
	m.queued = 0
	for _, peer := range m.peers.List() {
		if m.peers.TrySend(peer.ID, []byte{1}) == device.SendQueued {
			m.queued++
		}
	}
}

func (m *Model) Reset() {
	m.pending = false
	m.queued = 0
}

func (m *Model) IRQ() bool {
	m.poll()
	return m.pending
}
