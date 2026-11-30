// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirmwareImageMapping(t *testing.T) {
	for _, tc := range []struct{ name, version, value, want string }{
		{"image", "0.5", "{image: registry.example.com/team/uefi:1.0.0}", ""},
		{"digest", "0.5", "{image: registry.example.com/team/uefi@sha256:" + strings.Repeat("a", 64) + "}", ""},
		{"old", "0.4", "{image: registry.example.com/team/uefi:1.0.0}", "requires stack format 0.5"},
		{"empty", "0.5", "{}", "firmware mapping requires"},
		{"unknown", "0.5", "{source: foo}", "firmware mapping requires"},
		{"number", "0.5", "{image: 42}", "must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "vm.yaml")
			data := "version: \"" + tc.version + "\"\nname: lab\nvms:\n  host:\n    image: test\n    firmware: " + tc.value + "\n"
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			config, err := Load(path)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error=%v want %s", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if config.VMs["host"].Firmware != "" || config.VMs["host"].FirmwareImage == nil {
				t.Fatalf("config=%+v", config.VMs["host"])
			}
			normalized, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(normalized), "firmware:\n            image: registry.example.com") && !strings.Contains(string(normalized), "image: registry.example.com") {
				t.Fatalf("normalized=%s", normalized)
			}
			if strings.Contains(string(normalized), filepath.Dir(path)+"/registry") {
				t.Fatal("OCI reference treated as path")
			}
		})
	}
}
