// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import "testing"

type legacyListPeers struct {
	Peers
	connected bool
}

func (p *legacyListPeers) List() []PeerInfo {
	return []PeerInfo{{ID: "legacy", Port: "host", Connected: p.connected}}
}

func TestAppendPeersLegacyFallback(t *testing.T) {
	p := &legacyListPeers{}
	dst := make([]PeerInfo, 1, 2)
	dst[0] = PeerInfo{ID: "prefix"}
	for _, connected := range []bool{true, false, true} {
		p.connected = connected
		dst = AppendPeers(p, dst[:1])
		if len(dst) != 2 || dst[0].ID != "prefix" || dst[1] != (PeerInfo{ID: "legacy", Port: "host", Connected: connected}) {
			t.Fatalf("snapshot: %+v", dst)
		}
		dst[1].Port = "changed"
	}
}
