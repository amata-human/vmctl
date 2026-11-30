// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestTenKiBDatagramBoundaryAndQueueRecovery(t *testing.T) {
	l := &Link{connected: true, tx: make(chan []byte, 1)}
	payload := bytes.Repeat([]byte{0x5a}, 10*1024)
	if got := l.TrySend(payload); got != device.SendQueued {
		t.Fatalf("10 KiB datagram rejected: %v", got)
	}
	if got := l.TrySend([]byte{1}); got != device.SendFull {
		t.Fatalf("full queue: %v", got)
	}
	got := <-l.tx
	if !bytes.Equal(got, payload) {
		t.Fatal("datagram changed")
	}
	if l.TrySend(make([]byte, 10*1024+1)) != device.SendInvalid || len(l.tx) != 0 {
		t.Fatal("oversized datagram queued")
	}
	if l.TrySend([]byte{2}) != device.SendQueued {
		t.Fatal("oversized send poisoned queue")
	}
}

func TestTenKiBDatagramCrossesAuthenticatedTransport(t *testing.T) {
	a, b := pairForTest(identityForTest(t, "a"), identityForTest(t, "b"))
	left := openPeersForTest(t, Configuration{Port: "a", Peers: []PeerConfig{a}})
	right := openPeersForTest(t, Configuration{Port: "b", Peers: []PeerConfig{b}})
	waitForTest(t, "connected peers", func() bool { return left.List()[0].Connected && right.List()[0].Connected })
	want := bytes.Repeat([]byte{0xa5}, 10*1024)
	if left.TrySend(left.List()[0].ID, want) != device.SendQueued {
		t.Fatal("maximum datagram rejected")
	}
	waitForTest(t, "complete jumbo datagram", func() bool {
		m, ok := right.TryReceive()
		if !ok {
			return false
		}
		if m.From != right.List()[0].ID || !bytes.Equal(m.Data, want) {
			t.Fatal("datagram origin or contents changed")
		}
		return true
	})
	if left.TrySend(left.List()[0].ID, append(want, 0)) != device.SendInvalid {
		t.Fatal("oversized datagram accepted")
	}
	if left.TrySend(left.List()[0].ID, []byte{7}) != device.SendQueued {
		t.Fatal("next send blocked")
	}
	waitForTest(t, "recovery after oversize", func() bool {
		m, ok := right.TryReceive()
		if !ok {
			return false
		}
		if !bytes.Equal(m.Data, []byte{7}) {
			t.Fatal("unexpected frame")
		}
		return true
	})
}
