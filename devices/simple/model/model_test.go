// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package model

import (
	"bytes"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

type peers struct {
	members []device.PeerInfo
	results map[device.PeerID]device.SendResult
	sent    map[device.PeerID][]byte
	inbox   []device.Message
}

func (p *peers) List() []device.PeerInfo { return p.members }
func (p *peers) TrySend(to device.PeerID, data []byte) device.SendResult {
	p.sent[to] = bytes.Clone(data)
	return p.results[to]
}
func (p *peers) TryReceive() (device.Message, bool) {
	if len(p.inbox) == 0 {
		return device.Message{}, false
	}
	message := p.inbox[0]
	p.inbox = p.inbox[1:]
	return message, true
}

func TestBroadcast(t *testing.T) {
	p := &peers{
		members: []device.PeerInfo{
			{ID: "a", Port: "right", Connected: true},
			{ID: "b", Port: "right", Connected: true},
			{ID: "offline", Port: "right"},
			{ID: "full", Port: "right", Connected: true},
		},
		results: map[device.PeerID]device.SendResult{
			"a": device.SendQueued, "b": device.SendQueued,
			"offline": device.SendDisconnected, "full": device.SendFull,
		},
		sent: make(map[device.PeerID][]byte),
	}
	m, err := New("left", nil, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Write(0, Send, 42, 8)
	if got := m.Read(0, Send, 8); got != 2 {
		t.Fatalf("queued = %d, want 2", got)
	}
	for _, peer := range p.members {
		if !bytes.Equal(p.sent[peer.ID], []byte{1}) {
			t.Errorf("peer %s did not receive a doorbell attempt", peer.ID)
		}
	}
	if m.IRQ() {
		t.Fatal("broadcast interrupted its sender")
	}
	p.results["a"], p.results["b"] = device.SendDisconnected, device.SendFull
	m.Write(0, Send, 0, 8)
	if m.Read(0, Send, 8) != 0 {
		t.Fatal("send retained the previous queued count")
	}
}

func TestReceiveInterrupt(t *testing.T) {
	p := &peers{}
	m, err := New("right", nil, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.IRQ() || m.Read(0, Receive, 8) != 0 {
		t.Fatal("initial interrupt is pending")
	}
	p.inbox = []device.Message{{From: "a", Data: []byte{1}}, {From: "b", Data: []byte{1}}}
	for range 2 {
		if !m.IRQ() {
			t.Fatal("interrupt did not remain asserted until acknowledgement")
		}
	}
	if m.Read(0, Receive, 4) != 0 || m.Read(1, Receive, 8) != 0 || !m.IRQ() {
		t.Fatal("invalid access acknowledged the interrupt")
	}
	m.Write(0, Receive, 1, 8)
	if !m.IRQ() || m.Read(0, Receive, 8) != 1 || m.IRQ() || m.Read(0, Receive, 8) != 0 {
		t.Fatal("receive did not coalesce and acknowledge notifications")
	}
	p.inbox = []device.Message{{Data: []byte{1}}}
	if m.Read(0, Receive, 8) != 1 || m.IRQ() {
		t.Fatal("receive did not poll for a new notification")
	}
	p.inbox = []device.Message{{Data: []byte{1}}}
	if !m.IRQ() {
		t.Fatal("later notification did not reassert IRQ")
	}
	m.Reset()
	if m.IRQ() || m.Read(0, Send, 8) != 0 {
		t.Fatal("reset did not clear local state")
	}
}

func TestInvalidMessagesAndAccesses(t *testing.T) {
	p := &peers{inbox: []device.Message{{}, {Data: []byte{0}}, {Data: []byte{1, 1}}}}
	m, err := New("any-role", nil, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.IRQ() {
		t.Fatal("invalid notification asserted IRQ")
	}
	m.Write(1, Send, 1, 8)
	m.Write(0, Send, 1, 4)
	m.Write(0, 1, 1, 8)
	if m.Read(0, 1, 8) != 0 || m.Read(0, Send, 8) != 0 {
		t.Fatal("invalid access changed state")
	}
	if _, err := New("left", nil, nil, nil); err == nil {
		t.Fatal("nil peer interface was accepted")
	}
}
