// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package macaddr

import (
	"net"
	"testing"
)

func TestForIDIsStableLocallyAdministeredUnicast(t *testing.T) {
	first := ForID("node-id")
	if first != ForID("node-id") {
		t.Fatal("ForID is not deterministic")
	}
	if first == ForID("other-id") {
		t.Fatal("different IDs produced the same test MAC")
	}
	parsed, err := net.ParseMAC(first)
	if err != nil {
		t.Fatalf("ForID returned invalid MAC %q: %v", first, err)
	}
	if parsed[0]&0x02 == 0 || parsed[0]&0x01 != 0 {
		t.Fatalf("MAC %q is not locally administered unicast", first)
	}
}

func TestForAttachmentSeparatesMachineAndNetworkIdentity(t *testing.T) {
	base := ForAttachment("machine", "network")
	if base == ForAttachment("machine-2", "network") || base == ForAttachment("machine", "network-2") {
		t.Fatal("attachment identity did not include both machine and network")
	}
	if ForAttachment("ab", "c") == ForAttachment("a", "bc") {
		t.Fatal("attachment identity is ambiguous without field separation")
	}
}
