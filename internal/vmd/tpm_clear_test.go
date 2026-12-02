// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"github.com/NVIDIA/vmctl/internal/domain"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStageTPMClearUsesOnlyBoundTarget(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error { m.TPM = true; return nil }); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.Dir(), "machines", "target")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, cid := range []uint32{89, 90} {
		if err := broker.StageTPMClear(t.Context(), cid); err == nil {
			t.Fatalf("accepted CID %d", cid)
		}
	}
	service := PowerService{Broker: broker}
	for _, payload := range []string{`{"version":1,"operation":"stage_tpm_clear","action":"other-target"}`, `{"version":2,"operation":"stage_tpm_clear"}`} {
		conn := &memoryPowerConnection{input: bytes.NewReader([]byte(payload)), cid: 88}
		if err := service.handle(t.Context(), conn); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(conn.output.String(), `"error"`) {
			t.Fatal(conn.output.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "tpm.clear-pending")); !os.IsNotExist(err) {
		t.Fatalf("unexpected marker: %v", err)
	}
	conn := &memoryPowerConnection{input: bytes.NewReader([]byte(`{"version":1,"operation":"stage_tpm_clear"}`)), cid: 88}
	if err := service.handle(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conn.output.String(), `"tpm_clear_pending":true`) {
		t.Fatal(conn.output.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "tpm.clear-pending")); err != nil {
		t.Fatal(err)
	}
}
