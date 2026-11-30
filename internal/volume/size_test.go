// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package volume

import "testing"

func TestParseSizeUsesExplicitIECUnits(t *testing.T) {
	for value, want := range map[string]int64{
		"1KiB":  1 << 10,
		"8MiB":  8 << 20,
		"40GiB": 40 << 30,
		"2TiB":  2 << 40,
	} {
		got, err := ParseSize(value)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", value, got, err, want)
		}
	}
}

func TestParseSizeRejectsAmbiguousAndInvalidValues(t *testing.T) {
	for _, value := range []string{"", "0GiB", "-1GiB", "1GB", "1.5GiB", "GiB", "8388608TiB"} {
		if _, err := ParseSize(value); err == nil {
			t.Errorf("ParseSize(%q) succeeded", value)
		}
	}
}
