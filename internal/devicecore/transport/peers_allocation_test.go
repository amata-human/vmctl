// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestAppendPeersFreshDetachedAllocation(t *testing.T) {
	link := &Link{}
	p := &Peers{members: []member{{info: device.PeerInfo{ID: "host", Port: "host"}, link: link}}}
	prefix := device.PeerInfo{ID: "prefix"}
	dst := make([]device.PeerInfo, 1, 2)
	dst[0] = prefix
	allocations := testing.AllocsPerRun(1000, func() {
		for _, connected := range []bool{true, false} {
			link.mu.Lock()
			link.connected = connected
			link.mu.Unlock()
			dst = device.AppendPeers(p, dst[:1])
			if len(dst) != 2 || dst[0] != prefix || dst[1] != (device.PeerInfo{ID: "host", Port: "host", Connected: connected}) {
				t.Fatalf("snapshot: %+v", dst)
			}
			dst[1].Port = "mutated"
		}
	})
	if allocations != 0 {
		t.Fatalf("two snapshots: %g allocations", allocations)
	}
	first := p.List()
	first[0].Port = "changed"
	if p.List()[0].Port != "host" {
		t.Fatal("List snapshot is not detached")
	}
}

func BenchmarkAppendPeers(b *testing.B) {
	p := &Peers{members: []member{{info: device.PeerInfo{ID: "host", Port: "host"}, link: &Link{}}}}
	dst := make([]device.PeerInfo, 0, 1)
	b.ReportAllocs()
	for b.Loop() {
		dst = device.AppendPeers(p, dst[:0])
	}
}
