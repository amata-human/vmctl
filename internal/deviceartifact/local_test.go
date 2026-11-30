// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact

import "testing"

func TestNewerVersionComparesNumericComponents(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"2.34", "2.17", true}, {"2.17", "2.34", false}, {"2.4", "2.34", false}, {"2.10", "2.9", true}, {"2.17.1", "2.17", true}, {"2.17", "2.17.0", false}, {"2.017", "2.17", false}} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestDecodeDescriptorRejectsUnknownAndTrailingData(t *testing.T) {
	valid := `{"abi":2,"name":"simple","ports":{"left":{"pci":{"vendor_id":4660,"device_id":4592},"bars":[4096]},"right":{"pci":{"vendor_id":4660,"device_id":4592},"bars":[4096]}}}`
	if _, err := DecodeDescriptor([]byte(valid)); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"", valid + "{}", `{"abi":2,"unknown":true}`, `{"abi":2,"name":"simple","ports":{}}`} {
		if _, err := DecodeDescriptor([]byte(data)); err == nil {
			t.Errorf("accepted %q", data)
		}
	}
}
