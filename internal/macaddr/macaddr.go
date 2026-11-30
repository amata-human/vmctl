// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package macaddr

import (
	"crypto/sha256"
	"fmt"
)

func ForID(id string) string {
	digest := sha256.Sum256([]byte(id))
	// Set the locally administered bit and clear the multicast bit.
	digest[0] = (digest[0] | 0x02) & 0xfe
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", digest[0], digest[1], digest[2], digest[3], digest[4], digest[5])
}

func ForAttachment(machineID, networkID string) string {
	return ForID(machineID + "\x00" + networkID)
}
