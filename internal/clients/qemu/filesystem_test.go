// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
)

func TestFilesystemLaunchGrantRequiresDeclaration(t *testing.T) {
	for _, tt := range []struct {
		name, directory, want string
		declared              bool
	}{
		{name: "absent"},
		{name: "granted", declared: true, directory: "/private/device/files"},
		{name: "missing", declared: true, want: "device filesystem grant is missing"},
		{name: "relative", declared: true, directory: "relative", want: "device filesystem grant is missing"},
		{name: "undeclared", directory: "/private/device/files", want: "device filesystem was not declared"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := t.TempDir()
			dir, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := dir.Close(); err != nil {
					t.Error(err)
				}
			}()
			d := NativeDevice{Filesystem: tt.declared, FilesystemDirectory: tt.directory, Configuration: transport.Configuration{Port: "test"}}
			err = writeDeviceConfigurations(dir, path, []NativeDevice{d})
			if tt.want != "" {
				if err == nil || err.Error() != tt.want {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(path, nativeConfigName(0)))
			if err != nil {
				t.Fatal(err)
			}
			var config devicecore.Configuration
			if err := json.Unmarshal(data, &config); err != nil {
				t.Fatal(err)
			}
			if config.Filesystem != tt.directory {
				t.Fatal("filesystem grant missing")
			}
			if !tt.declared {
				var fields map[string]any
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				if _, exists := fields["filesystem"]; exists {
					t.Fatal("stateless launch contract changed")
				}
			}
		})
	}
}
