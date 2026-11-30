// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestLinkConsumeTransfersAndWriterOwnsBytes(t *testing.T) {
	l := &Link{connected: true, tx: make(chan []byte, 1), txBuffers: make(chan []byte, 1)}
	data := device.AcquirePacket(100)
	for i := range data {
		data[i] = byte(i)
	}
	want := bytes.Clone(data)
	address := &data[0]
	if l.SendConsume(data) != device.SendQueued {
		t.Fatal("send failed")
	}
	queued := <-l.tx
	if &queued[0] != address {
		t.Fatal("send copied packet")
	}
	batch := l.prepareTX(nil, queued)
	recycled := <-l.txBuffers
	clear(recycled)
	if !bytes.Equal(batch[4:], want) {
		t.Fatal("writer batch aliases released frame")
	}
	device.ReleasePacketConsume(recycled)
	for _, payload := range [][]byte{nil, make([]byte, MaxMessage+1)} {
		if l.SendConsume(payload) != device.SendInvalid {
			t.Fatal("invalid accepted")
		}
	}
	l.connected = false
	if l.SendConsume(device.AcquirePacket(100)) != device.SendDisconnected {
		t.Fatal("offline send accepted")
	}
}
