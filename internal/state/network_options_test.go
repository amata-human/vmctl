// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import "testing"

func TestNetworkOptionsMigrationPreservesExistingNetworks(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 38)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO networks (id, name, bridge, mtu, created_at, stack)
VALUES ('legacy', 'fabric', 'vmbfabric', 9000, '2026-09-17T00:00:00Z', 'demo')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	network, err := store.ResolveNetwork(t.Context(), "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if network.Options.ForwardLLDP || network.Name != "fabric" || network.Bridge != "vmbfabric" || network.MTU != 9000 || network.Stack != "demo" {
		t.Fatalf("migrated network = %#v", network)
	}
}
