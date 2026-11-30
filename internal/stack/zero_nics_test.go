// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestStackNICDefaultsByFormat(t *testing.T) {
	for _, version := range []string{"", "0.1", "0.2", "0.3", "0.4", "0.5", "0.6", "0.7"} {
		for _, test := range []struct {
			name, field string
			want        []NICConfig
		}{
			{"omitted", "", []NICConfig{{Network: "default"}}},
			{"null", "    nics: null\n", []NICConfig{{Network: "default"}}},
			{"empty", "    nics: []\n", []NICConfig{}},
			{"explicit", "    nics: [{network: isolated}]\n", []NICConfig{{Network: "isolated"}}},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				prefix := ""
				if version != "" {
					prefix = fmt.Sprintf("version: %q\n", version)
				}
				want := test.want
				if test.name == "empty" && version != "0.6" && version != "0.7" {
					want = []NICConfig{{Network: "default"}}
				}
				config, err := Load(writeConfig(t, prefix+"name: lab\nvms:\n  node:\n    image: base\n"+test.field))
				if err != nil {
					t.Fatal(err)
				}
				if got := config.VMs["node"].NICs; !reflect.DeepEqual(got, want) {
					t.Fatalf("NICs = %#v, want %#v", got, want)
				}
				normalized, err := Marshal(config)
				if err != nil {
					t.Fatal(err)
				}
				if (version == "0.6" || version == "0.7") && test.name == "empty" && !strings.Contains(string(normalized), "nics: []") {
					t.Fatalf("normalized output lost explicit empty NICs:\n%s", normalized)
				}
				reloaded, err := Load(writeConfig(t, string(normalized)))
				if err != nil {
					t.Fatal(err)
				}
				if got := reloaded.VMs["node"].NICs; !reflect.DeepEqual(got, want) {
					t.Fatalf("reloaded NICs = %#v, want %#v", got, want)
				}
			})
		}
	}
}

func TestStackFormatV6RetainsNativeDevicesVolumesLinksAndBuilds(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(writeConfig(t, fmt.Sprintf(`version: "0.6"
name: lab
devices:
  nic: {image: registry.example/mlx5:latest}
volumes:
  data: {size: 1GiB}
networks:
  provision:
    options: {forward-lldp: true}
    link: {interface: provision0}
vms:
  host:
    image: {build: {path: %q}}
    nics: []
    volumes: [{source: data}]
    devices:
      nic: {source: nic, port: host}
`, dir)))
	if err != nil {
		t.Fatal(err)
	}
	if len(config.VMs["host"].NICs) != 0 || len(config.VMs["host"].Devices) != 1 || len(config.ImageBuilds()) != 1 {
		t.Fatalf("format 0.6 lost existing features: %#v", config)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(writeConfig(t, string(normalized))); err != nil {
		t.Fatalf("reload format 0.6: %v", err)
	}
}

func TestStackFormatV6ZeroNICsPreservesFirmwareAndMachineType(t *testing.T) {
	for _, firmware := range []string{"/firmware/stock.fd", "{image: registry.example.com/team/uefi:1.0.0}"} {
		t.Run(firmware, func(t *testing.T) {
			config, err := Load(writeConfig(t, "version: \"0.6\"\nvms:\n  host:\n    image: base\n    arch: aarch64\n    machine_type: virt,gic-version=3\n    nics: []\n    firmware: "+firmware+"\n"))
			if err != nil {
				t.Fatal(err)
			}
			normalized, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			reloaded, err := Load(writeConfig(t, string(normalized)))
			if err != nil {
				t.Fatal(err)
			}
			before, after := config.VMs["host"], reloaded.VMs["host"]
			if after.NICs == nil || len(after.NICs) != 0 || after.MachineType != "virt,gic-version=3" || after.Firmware != before.Firmware || !reflect.DeepEqual(after.FirmwareImage, before.FirmwareImage) {
				t.Fatalf("normalized configuration lost zero NICs, machine type, or firmware: before=%+v after=%+v\n%s", before, after, normalized)
			}
		})
	}
}
