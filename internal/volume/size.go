// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package volume

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ParseSize accepts an integer followed by an explicit IEC unit.
func ParseSize(value string) (int64, error) {
	units := []struct {
		suffix string
		factor int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}}
	for _, unit := range units {
		if !strings.HasSuffix(value, unit.suffix) {
			continue
		}
		raw := strings.TrimSuffix(value, unit.suffix)
		amount, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || amount <= 0 || amount > math.MaxInt64/unit.factor {
			return 0, fmt.Errorf("volume size %q must be a positive integer followed by KiB, MiB, GiB, or TiB", value)
		}
		return amount * unit.factor, nil
	}
	return 0, fmt.Errorf("volume size %q must be a positive integer followed by KiB, MiB, GiB, or TiB", value)
}
