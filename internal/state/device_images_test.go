// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDeviceImageMigrationPreservesBuildAndPersistsPin(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 42)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO virtual_devices(id,name,stack,build,library,descriptor) VALUES('old','lab/old','lab','/source','/device.so','{"abi":2,"name":"simple"}')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := MustNew(dir)
	devices, err := s.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].Build != "/source" || devices[0].Image != "" || devices[0].ImageDigest != "" || devices[0].Library != "/device.so" || devices[0].Phase != "ready" {
		t.Fatalf("migration changed existing build identity: %+v", devices)
	}
	d := domain.VirtualDevice{ID: "new", Name: "other/simple", Stack: "other", Image: "nvcr.io/acme/simple:1.0.0", ImageDigest: "sha256:" + strings.Repeat("a", 64), Library: "/cache/device.so", Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "simple"}}
	if err := s.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = MustNew(dir)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	devices, err = s.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.Phase = "ready"
	if len(devices) != 2 || !reflect.DeepEqual(devices[1], d) {
		t.Fatalf("image identity did not survive reopening: %+v", devices)
	}
}
