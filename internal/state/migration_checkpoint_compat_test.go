// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"bytes"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
	"testing"
)

func TestCheckpointMigrationPreservesDefaultKey(t *testing.T) {
	for _, version := range []int64{58, 59} {
		for _, previewFields := range []bool{false, true} {
			name := fmt.Sprintf("released-schema-%d", version)
			if previewFields {
				name += "-existing-checkpoint-fields"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				db := openStoreAtMigrationVersion(t, dir, version)
				var before identity.Key
				if err := db.QueryRow(`SELECT id,seed FROM keys WHERE "default"=TRUE`).Scan(&before.ID, &before.Seed); err != nil {
					t.Fatal(err)
				}
				if previewFields {
					for _, query := range []string{
						"ALTER TABLE machine_boot_intents ADD COLUMN restore_execution TEXT NOT NULL DEFAULT ''",
						"ALTER TABLE machine_boot_intents ADD COLUMN leave_paused INTEGER NOT NULL DEFAULT 0",
					} {
						if _, err := db.Exec(query); err != nil {
							t.Fatal(err)
						}
					}
				}
				closeTestResource(t, db)
				store := MustNew(dir)
				t.Cleanup(func() { closeTestResource(t, store) })
				after, err := store.DefaultKey(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if before.ID != after.ID || !bytes.Equal(before.Seed, after.Seed) {
					t.Fatal("checkpoint migration rotated default key")
				}
				intent := &domain.BootIntent{ID: "restore", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, RestoreExecution: "/execution.bin", LeavePaused: true}
				if err := store.Add(t.Context(), domain.Machine{ID: "node", Name: "node", State: domain.MachineStopped, BootIntent: intent}); err != nil {
					t.Fatal(err)
				}
				got, err := store.Resolve(t.Context(), "node")
				if err != nil {
					t.Fatal(err)
				}
				if got.BootIntent == nil || got.BootIntent.RestoreExecution != intent.RestoreExecution || !got.BootIntent.LeavePaused {
					t.Fatal("checkpoint boot state was not persisted")
				}
			})
		}
	}
}
