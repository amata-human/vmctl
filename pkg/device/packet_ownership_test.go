// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"fmt"
	"sync"
	"testing"
)

func TestPacketPoolRejectsUndersizedBuffers(t *testing.T) {
	// Isolate the cache so each undersized release precedes a usable buffer.
	// No test using the package caches may run in parallel with this test.
	saved := packetBuffers
	t.Cleanup(func() { packetBuffers = saved })
	for _, capacity := range []int{96, 128, 384, 416, 1792, 2047, 2049, 16383, 16385, 65535} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			for i := range packetBuffers {
				packetBuffers[i] = make(chan []byte, packetCacheDepth)
			}
			size := 2048
			for _, class := range packetSizes {
				if capacity < class {
					size = class
					break
				}
			}
			usable := AcquirePacket(size)
			ReleasePacketConsume(make([]byte, 0, capacity))
			// A short packet still owns its entire size-class backing buffer.
			ReleasePacketConsume(usable[:64])
			before := PacketAllocationCounts()
			packet := AcquirePacket(size)
			defer ReleasePacketConsume(packet)
			if len(packet) != size || cap(packet) != size {
				t.Fatalf("buffer length/capacity = %d/%d, want %d/%d", len(packet), cap(packet), size, size)
			}
			if after := PacketAllocationCounts(); after != before {
				t.Fatalf("undersized release forced allocation despite a cached usable buffer: before=%v after=%v", before, after)
			}
		})
	}
}

func TestPacketPoolSteadyState(t *testing.T) {
	for _, size := range []int{1514, 9000, 65536} {
		b := AcquirePacket(size)
		ReleasePacketConsume(b)
		if a := testing.AllocsPerRun(1000, func() { b := AcquirePacket(size); b[0] = 1; ReleasePacketConsume(b) }); a != 0 {
			t.Fatalf("size=%d allocations=%v", size, a)
		}
	}
}

func TestPacketPoolConcurrentOwners(t *testing.T) {
	var wg sync.WaitGroup
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func(mark byte) {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				b := AcquirePacket(1514)
				for j := range b {
					b[j] = mark
				}
				for _, v := range b {
					if v != mark {
						t.Error("aliased owners")
						return
					}
				}
				ReleasePacketConsume(b)
			}
		}(byte(worker))
	}
	wg.Wait()
}

func BenchmarkPacketOwnership(b *testing.B) {
	for b.Loop() {
		p := AcquirePacket(1514)
		p[0] = 1
		ReleasePacketConsume(p)
	}
}

// A receive burst keeps buffers owned downstream until the burst drains.
// Repeated bursts must reuse that working set rather than allocate per packet.
func TestPacketPoolReusesLargeReceiveBurst(t *testing.T) {
	for _, size := range []int{1530, 9030, 65536} {
		var frames [512][]byte
		allocations := testing.AllocsPerRun(5, func() {
			for i := range frames {
				frames[i] = AcquirePacket(size)
				frames[i][0] = byte(i)
			}
			for i := range frames {
				if frames[i][0] != byte(i) {
					t.Fatal("in-flight buffers alias")
				}
				ReleasePacketConsume(frames[i])
				frames[i] = nil
			}
		})
		if allocations != 0 {
			t.Errorf("size=%d allocations per warmed receive burst = %v, want 0", size, allocations)
		}
	}
}

func TestPacketAllocationCounters(t *testing.T) {
	for i, size := range []int{2048, 16384, 65536} {
		held := make([][]byte, packetCacheDepth+1)
		before := PacketAllocationCounts()
		for j := range held {
			held[j] = AcquirePacket(size)
		}
		after := PacketAllocationCounts()
		if after[i] <= before[i] {
			t.Fatal("exhausted cache did not count allocation")
		}
		for _, b := range held {
			ReleasePacketConsume(b)
		}
		before = PacketAllocationCounts()
		for range 100 {
			b := AcquirePacket(size)
			ReleasePacketConsume(b)
		}
		if PacketAllocationCounts() != before {
			t.Fatal("cache hits counted as allocations")
		}
	}
	before := PacketAllocationCounts()
	b := AcquirePacket(65537)
	after := PacketAllocationCounts()
	ReleasePacketConsume(b)
	if after[3] != before[3]+1 {
		t.Fatal("oversized allocation not counted")
	}
}
