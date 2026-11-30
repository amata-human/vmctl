// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import "github.com/NVIDIA/vmctl/internal/domain"

func groupForwardMask(options domain.NetworkOptions) uint16 {
	if options.ForwardLLDP {
		// Bit 14 forwards the LLDP multicast destination 01:80:c2:00:00:0e.
		return 1 << 14
	}
	return 0
}
