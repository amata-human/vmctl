// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "testing"

func TestNativeUplinkDoesNotConsumeGuestNICSlot(t *testing.T) {
	m := Machine{NICs: []MachineNIC{{NetworkID: "fabric", NativeDevice: "nic"}, {NetworkID: "admin"}}, Runtime: &Runtime{NICs: []RuntimeNIC{{NetworkID: "fabric"}, {NetworkID: "admin"}}}}
	NormalizeMachineNICs(&m)
	if GuestNICCount(m.NICs) != 1 || m.NICs[0].Slot != 0 || m.NICs[1].Slot != 1 {
		t.Fatalf("NIC placement: %+v", m.NICs)
	}
	if m.Runtime.NICs[0].DeviceID != "" || m.Runtime.NICs[0].NetdevID != "" || m.Runtime.NICs[1].DeviceID == "" {
		t.Fatalf("runtime invented a guest uplink NIC: %+v", m.Runtime.NICs)
	}
}

func TestNativeSlotRemainsStable(t *testing.T) {
	m := Machine{NICs: []MachineNIC{{AttachmentID: "existing", NetworkID: "native", NativeDevice: "mlx5", Slot: 33}, {NetworkID: "new"}}}
	NormalizeMachineNICs(&m)
	if m.NICs[0].Slot != 33 || m.NICs[1].Slot != 0 {
		t.Fatalf("slots: %+v", m.NICs)
	}
}
