// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package firmware

import (
	"strconv"
	"strings"
)

// ParseVersion parses the three unsigned 16-bit fields used by NIC firmware
// identity readback. Other component version formats remain opaque strings.
func ParseVersion(value string) (result [3]uint16, err error) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return result, invalid("NIC version requires three numeric fields")
	}
	for i, part := range parts {
		v, cause := strconv.ParseUint(part, 10, 16)
		if cause != nil {
			return result, failure("NIC version field is invalid", cause)
		}
		result[i] = uint16(v)
	}
	return
}
