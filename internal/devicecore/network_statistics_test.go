// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package devicecore

import "testing"

func TestNetworkResetCountsDiscardedFrames(t *testing.T) {
	e := &networkEndpoint{rx: make(chan []byte, 3), tx: make(chan []byte, 3), notifier: &networkNotifier{}}
	e.rx <- make([]byte, 60)
	e.tx <- make([]byte, 60)
	e.tx <- make([]byte, 60)
	e.Reset()
	e.Reset()
	got := e.PacketStatistics()
	if got["rx_reset_drops"] != 1 || got["tx_reset_drops"] != 2 {
		t.Fatal(got)
	}
}
