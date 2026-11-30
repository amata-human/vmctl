// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestMSIXWordsPreservesHighVectorsAndMasksLastWord(t *testing.T) {
	s := &Setup{}
	words := [4]uint64{1, 1 << 63, 2, ^uint64(0)}
	if err := s.MSIXWords(228, func(word uint32) uint64 { value := words[word]; words[word] = 0; return value }); err != nil {
		t.Fatal(err)
	}
	m := &attachedModel{Setup: s}
	for word, want := range []uint64{1, 1 << 63, 2, (1 << 36) - 1} {
		if got := m.MSIXPendingWord(uint32(word)); got != want {
			t.Fatalf("word %d=%x want=%x", word, got, want)
		}
		if got := m.MSIXPendingWord(uint32(word)); got != 0 {
			t.Fatalf("replayed word %d=%x", word, got)
		}
	}
	if got := m.MSIXPendingWord(4); got != 0 {
		t.Fatalf("out-of-range word=%x", got)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if got := m.MSIXPendingWord(0); got != 0 {
		t.Fatalf("closed callback=%x", got)
	}
}

func TestMSIXDeclarationDispatchAndSeal(t *testing.T) {
	var declaration *Setup
	pending := uint64(0xff)
	m, err := configure("left", metadataPeers{}, func(s *Setup) error {
		declaration = s
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.MSIX(3, func() uint64 { v := pending; pending = 0; return v }); err != nil {
			return err
		}
		return s.Attach()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if m.description().MSIXVectors != 3 || m.MSIXPending() != 7 || m.MSIXPending() != 0 {
		t.Fatal("MSI-X mask or declaration")
	}
	if err := declaration.MSIX(2, func() uint64 { return 0 }); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("seal: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	pending = 7
	if m.MSIXPending() != 0 {
		t.Fatal("closed MSI-X callback invoked")
	}
}

func TestInvalidMSIXDeclarations(t *testing.T) {
	for _, vectors := range []uint32{0, 65} {
		_, err := configure("left", metadataPeers{}, func(s *Setup) error { return s.MSIX(vectors, func() uint64 { return 0 }) })
		if err == nil || err.Error() != "device MSI-X requires one declaration of 1 to 64 vectors and a notification handler" {
			t.Fatalf("vectors %d: %v", vectors, err)
		}
	}
	for _, intx := range []bool{false, true} {
		_, err := configure("left", metadataPeers{}, func(s *Setup) error {
			if err := basicSetup(s); err != nil {
				return err
			}
			if intx {
				if err := s.INTx(func() bool { return false }); err != nil {
					return err
				}
			} else {
				for range 5 {
					if err := s.BAR(4096, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
						return err
					}
				}
			}
			if err := s.MSIX(32, func() uint64 { return 0 }); err != nil {
				return err
			}
			return s.Attach()
		})
		if err == nil {
			t.Fatalf("accepted MSI-X conflict, INTx=%t", intx)
		}
	}
}

func TestMSIXLimitsAndMutualExclusion(t *testing.T) {
	s := &Setup{}
	if err := s.MSIX(64, func() uint64 { return ^uint64(0) }); err != nil {
		t.Fatal(err)
	}
	m := &attachedModel{Setup: s}
	if !s.layout.NoINTx || m.MSIXPending() != ^uint64(0) {
		t.Fatal("64th vector lost")
	}
	const declaration = "device MSI-X requires one declaration of 1 to 64 vectors and a notification handler"
	if err := s.MSIX(1, func() uint64 { return 0 }); err == nil || err.Error() != declaration {
		t.Fatalf("duplicate: %v", err)
	}
	if err := (&Setup{}).MSIX(1, nil); err == nil || err.Error() != declaration {
		t.Fatalf("missing handler: %v", err)
	}
	const conflict = "device INTx and MSI-X declarations are mutually exclusive"
	if err := s.INTx(func() bool { return false }); err == nil || err.Error() != conflict {
		t.Fatalf("INTx after MSI-X: %v", err)
	}
	s = &Setup{}
	if err := s.INTx(func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if err := s.MSIX(1, func() uint64 { return 0 }); err == nil || err.Error() != conflict {
		t.Fatalf("MSI-X after INTx: %v", err)
	}
}
