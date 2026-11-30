// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"encoding/json"
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeLaunchPreservesParameters(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	d := NativeDevice{Configuration: transport.Configuration{Port: "host"}, Parameters: map[string]string{"mac": "02:00:00:01:00:02"}}
	err = writeDeviceConfigurations(f, dir, []NativeDevice{d})
	closeErr := f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	data, err := os.ReadFile(filepath.Join(dir, nativeConfigName(0)))
	if err != nil {
		t.Fatal(err)
	}
	var c devicecore.Configuration
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	if c.Parameters["mac"] != d.Parameters["mac"] {
		t.Fatal("launch lost shared parameters")
	}
}
