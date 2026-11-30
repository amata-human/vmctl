// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicecore

import (
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestNetworkConsumeTransfersAndResetDiscards(t *testing.T) {
	e := &networkEndpoint{tx: make(chan []byte, 1), rx: make(chan []byte, 1), stop: make(chan struct{}), notifier: &networkNotifier{}}
	frame := device.AcquirePacket(1514)
	address := &frame[0]
	if e.TransmitConsume(frame) != device.SendQueued {
		t.Fatal("send failed")
	}
	queued := <-e.tx
	if &queued[0] != address {
		t.Fatal("send copied frame")
	}
	e.tx <- queued
	if e.TransmitConsume(device.AcquirePacket(1514)) != device.SendFull {
		t.Fatal("full queue accepted")
	}
	e.rx <- device.AcquirePacket(1514)
	e.Reset()
	if len(e.tx) != 0 || len(e.rx) != 0 {
		t.Fatal("reset retained packets")
	}
}

func BenchmarkNetworkBufferHandoff(b *testing.B) {
	for _, owned := range []bool{false, true} {
		name := "borrowed"
		if owned {
			name = "consume"
		}
		b.Run(name, func(b *testing.B) {
			e := &networkEndpoint{tx: make(chan []byte, 1), stop: make(chan struct{})}
			frame := make([]byte, 1514)
			b.ReportAllocs()
			for b.Loop() {
				var result device.SendResult
				if owned {
					p := device.AcquirePacket(len(frame))
					copy(p, frame)
					result = e.TransmitConsume(p)
				} else {
					result = e.TransmitResult(frame)
				}
				if result != device.SendQueued {
					b.Fatal(result)
				}
				device.ReleasePacketConsume(<-e.tx)
			}
		})
	}
}
