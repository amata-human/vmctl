// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

func BridgeNameForID(id string) string {
	return interfaceName("vmb", id)
}
