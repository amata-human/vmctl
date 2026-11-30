// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func awaitChange(t *testing.T, s device.PeerSubscription) {
	t.Helper()
	select {
	case _, ok := <-s.Changes():
		if !ok {
			t.Fatal("subscription closed early")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("peer notification missing")
	}
}

func TestSubscriptionsIndependentCoalescedAndConcurrentClose(t *testing.T) {
	var hub notifications
	first, second := hub.subscribe(), hub.subscribe()
	defer first.Close()
	defer second.Close()
	awaitChange(t, first)
	awaitChange(t, second)
	for range 1000 {
		hub.notify()
	}
	awaitChange(t, first)
	awaitChange(t, second)
	select {
	case <-first.Changes():
		t.Fatal("hints did not coalesce")
	default:
	}
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 1000 {
				s := hub.subscribe()
				hub.notify()
				s.Close()
				s.Close()
			}
		})
	}
	hub.close()
	workers.Wait()
	hub.notify()
	late := hub.subscribe()
	defer late.Close()
	if _, ok := <-late.Changes(); ok {
		t.Fatal("closed hub accepted subscriber")
	}
	for range first.Changes() {
	} // Buffered hints may precede the close.
	for range second.Changes() {
	}
}

func TestSendFullWakesOnlyWhenCapacityReturns(t *testing.T) {
	var hub notifications
	s := hub.subscribe()
	defer s.Close()
	awaitChange(t, s)
	l := &Link{connected: true, tx: make(chan []byte, 1), changes: &hub}
	if l.TrySend([]byte{1}) != device.SendQueued || l.TrySend([]byte{2}) != device.SendFull {
		t.Fatal("queue not full")
	}
	<-l.tx
	l.sendCapacityRestored()
	awaitChange(t, s)
	l.sendCapacityRestored()
	select {
	case <-s.Changes():
		t.Fatal("writable queue caused an idle wakeup loop")
	default:
	}
	if l.TrySend([]byte{2}) != device.SendQueued {
		t.Fatal("retry after wakeup failed")
	}
}

func TestPeerChangesDriveConnectReceiveAndDisconnectWithoutPolling(t *testing.T) {
	a, b := pairForTest(identityForTest(t, "a"), identityForTest(t, "b"))
	left := openPeersForTest(t, Configuration{Port: "a", Peers: []PeerConfig{a}})
	sub := left.Subscribe()
	defer sub.Close()
	right := openPeersForTest(t, Configuration{Port: "b", Peers: []PeerConfig{b}})
	other := right.Subscribe()
	defer other.Close()
	for !left.List()[0].Connected {
		awaitChange(t, sub)
	}
	for !right.List()[0].Connected {
		awaitChange(t, other)
	}
	if right.TrySend(left.List()[0].ID, []byte("payload")) == device.SendQueued {
		t.Fatal("unauthorized peer ID accepted")
	}
	if right.TrySend(device.PeerID(b.Transport.PeerID), []byte("payload")) != device.SendQueued {
		t.Fatal("send failed")
	}
	for {
		message, ok := left.TryReceive()
		if ok {
			if string(message.Data) != "payload" {
				t.Fatalf("wrong message: %v", message)
			}
			break
		}
		awaitChange(t, sub)
	}
	if err := right.Close(); err != nil {
		t.Fatal(err)
	}
	for left.List()[0].Connected {
		awaitChange(t, sub)
	}
}
