// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

// AppendingPeers optionally provides snapshots in caller-owned storage. AppendPeers
// appends current membership and connection state to dst, preserving its prefix.
// Implementations never retain dst. Concurrent callers must use separate buffers.
// The returned entries are detached from the provider, just as with Peers.List.
type AppendingPeers interface {
	Peers
	AppendPeers(dst []PeerInfo) []PeerInfo
}

// AppendPeers appends a fresh peer snapshot to dst. Providers implementing
// AppendingPeers reuse available capacity; older providers fall back to List.
// Callers replacing a previous snapshot should pass their buffer[:0].
func AppendPeers(peers Peers, dst []PeerInfo) []PeerInfo {
	if p, ok := peers.(AppendingPeers); ok {
		return p.AppendPeers(dst)
	}
	return append(dst, peers.List()...)
}
