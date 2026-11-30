// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import "testing"

func TestDeviceParametersMigrateExistingCatalog(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 48)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO virtual_devices(id,name,stack,build,library,descriptor) VALUES('existing','lab/nic','lab','source','/device.so','{"abi":2,"name":"fixture","ports":{}}')`); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	s := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, s) })
	devices, err := s.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].ID != "existing" || len(devices[0].Parameters) != 0 {
		t.Fatal("migration changed existing identity")
	}
}
