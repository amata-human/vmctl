// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import "sync/atomic"

// Packet buffers have one owner. Consume methods take ownership on every result,
// including rejection. The caller must not retain aliases after calling them.
// Borrowed APIs (TrySend/TransmitResult) retain their existing copy contracts.
// Bounded size-class caches avoid boxing []byte in sync.Pool on every release.
// Retain bursts spanning multiple transport/router queues in every size class.
// Storage is allocated on demand; the cache bounds retention, not traffic.
const packetCacheDepth = 1024

var packetBuffers = [...]chan []byte{make(chan []byte, packetCacheDepth), make(chan []byte, packetCacheDepth), make(chan []byte, packetCacheDepth)}
var packetAllocationCounts [4]atomic.Uint64

// PacketAllocationCounts returns cumulative buffer allocations for the 2 KiB,
// 16 KiB, 64 KiB, and oversized classes. Cache hits do not increment counters.
// Each counter is atomic; the combined snapshot is not transactional.
func PacketAllocationCounts() (counts [4]uint64) {
	for i := range counts {
		counts[i] = packetAllocationCounts[i].Load()
	}
	return
}

var packetSizes = [...]int{2048, 16384, 65536}

// AcquirePacket returns exclusive, uninitialized storage. Initialize every byte
// before exposing it. The caller must eventually transfer or ReleasePacketConsume.
func AcquirePacket(size int) []byte {
	for i, capacity := range packetSizes {
		if size > capacity {
			continue
		}
		select {
		case b := <-packetBuffers[i]:
			if cap(b) >= size {
				return b[:size]
			}
		default:
		}
		packetAllocationCounts[i].Add(1)
		return make([]byte, size, capacity)
	}
	packetAllocationCounts[3].Add(1)
	return make([]byte, size)
}

// ReleasePacketConsume consumes exclusive storage. No alias may be read, written,
// or released afterward. Only exact size-class capacities are cached; other
// capacities and excess cached buffers are collected.
func ReleasePacketConsume(b []byte) {
	if cap(b) == 0 {
		return
	}
	for i, capacity := range packetSizes {
		if cap(b) != capacity {
			continue
		}
		select {
		case packetBuffers[i] <- b[:0]:
		default:
		}
		return
	}
}

type PacketConsumer interface{ TransmitConsume([]byte) SendResult }
type PeerConsumer interface {
	SendConsume(PeerID, []byte) SendResult
}

// SendConsume consumes data even when the peer implementation only supports the
// borrowed copying API. Borrowing ends before the buffer is returned to the pool.
func SendConsume(peers Peers, to PeerID, data []byte) SendResult {
	if p, ok := peers.(PeerConsumer); ok {
		return p.SendConsume(to, data)
	}
	result := peers.TrySend(to, data)
	ReleasePacketConsume(data)
	return result
}
