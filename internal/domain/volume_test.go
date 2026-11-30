// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "testing"

// Slot 0 keeps the serial guests saw before a target could hold two media.
func TestMediaVolumeSerialKeepsSlotZeroAndSeparatesSlots(t *testing.T) {
	for _, tc := range []struct {
		slot int
		want string
	}{{0, "d6a62eb8ca1e49d97ccf"}, {1, "a48f4e29fca761422165"}} {
		if got := MediaVolumeSerial("bmc", "target", tc.slot); got != tc.want {
			t.Errorf("slot %d serial = %q, want %q", tc.slot, got, tc.want)
		}
	}
}
