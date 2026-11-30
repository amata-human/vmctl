// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package native

import "testing"

func TestBAR64ReservesUpperSlotAndPreservesCallbackIndex(t *testing.T) {
	s := &Setup{}
	read := func(uint64, uint32) uint64 { return 73 }
	if err := s.BAR(4096, read, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.BAR(4096, read, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.BAR64(512<<20, read, nil); err != nil {
		t.Fatal(err)
	}
	if s.layout.BAR64Mask != 4 || len(s.regions) != 4 || s.layout.BARs[3] != 0 || s.regions[2].read(0, 4) != 73 {
		t.Fatal(s.layout)
	}
	if err := s.BAR(4096, read, nil); err != nil {
		t.Fatal(err)
	}
	if s.layout.BARs[4] != 4096 {
		t.Fatal(s.layout)
	}
	before := len(s.regions)
	if s.BAR64(4096, read, nil) == nil || len(s.regions) != before {
		t.Fatal("invalid pair mutated setup")
	}
}
