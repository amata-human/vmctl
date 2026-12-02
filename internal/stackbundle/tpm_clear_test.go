// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/tpmclear"
)

func TestTPMClearRequestSurvivesSnapshotTransfer(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprintf("pending=%t", pending), func(t *testing.T) {
			s, bundlePath, _ := fixture(t)
			if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error { m.TPM = true; return nil }); err != nil {
				t.Fatal(err)
			}
			tpmDir := filepath.Join(s.Store.Dir(), "machines", "one", "tpm")
			if err := os.MkdirAll(tpmDir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"tpm2-00.permall", "vmctl-manufactured.json"} {
				if err := os.WriteFile(filepath.Join(tpmDir, name), []byte("original TPM identity"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if pending {
				if err := tpmclear.StageClear(tpmDir); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Freeze(t.Context(), "cluster", bundlePath); err != nil {
				t.Fatal(err)
			}
			bundle, err := Read(t.Context(), bundlePath)
			if err != nil {
				t.Fatal(err)
			}
			file, found := bundle.Machines["one"].Files["tpm.clear-pending"]
			if found != pending {
				t.Fatalf("captured pending request = %t, want %t", found, pending)
			}
			if pending && (file.Size != 0 || file.SHA256 == "") {
				t.Fatalf("pending marker was not recorded as an empty verified chunk: %+v", file)
			}
			// Remove all source-host state: restoration must depend on the
			// bundle and destination store, not the original pending marker.
			if err := os.RemoveAll(s.Store.Dir()); err != nil {
				t.Fatal(err)
			}
			s.Store = state.MustNew(t.TempDir())
			fixtureBase(t, s.Store)
			check := func(id string) error {
				if id != "one" {
					return nil
				}
				dir := filepath.Join(s.Store.Dir(), "machines", id)
				info, err := os.Stat(filepath.Join(dir, "tpm.clear-pending"))
				if pending {
					if err != nil {
						return fmt.Errorf("pending clear lost before guest restore: %w", err)
					}
					if info.Size() != 0 || info.Mode().Perm() != 0600 {
						return fmt.Errorf("restored marker size=%d mode=%v", info.Size(), info.Mode())
					}
				} else if !os.IsNotExist(err) {
					return fmt.Errorf("snapshot without a pending clear acquired a marker: %v", err)
				}
				data, err := os.ReadFile(filepath.Join(dir, "tpm", "tpm2-00.permall"))
				if err != nil {
					return err
				}
				if string(data) != "original TPM identity" {
					return fmt.Errorf("restored TPM contents changed: %q", data)
				}
				return nil
			}
			s.RestoreMachine = func(_ context.Context, id, _, _ string) error { return check(id) }
			s.UnfreezeMachine = func(_ context.Context, id string) (domain.Machine, error) {
				return domain.Machine{}, check(id)
			}
			if err := s.Restore(t.Context(), bundlePath); err != nil {
				t.Fatal(err)
			}
		})
	}
}
