// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDefaultVolumeAttachmentRoundTrip(t *testing.T) {
	for _, primary := range []string{"", "      default: {}\n", "      default:\n        controller: nvme\n"} {
		t.Run(primary, func(t *testing.T) {
			input := "version: '0.6'\nvolumes:\n  data: {size: 1GiB}\nvms:\n  node:\n    image: base\n    volumes:\n" + primary + "      storage:\n        source: data\n        controller: nvme\n        read_only: true\n"
			config, err := decode("/tmp/default.yaml", []byte(input))
			if err != nil {
				t.Fatal(err)
			}
			vm := config.VMs["node"]
			want := ""
			if strings.Contains(primary, "nvme") {
				want = "nvme"
			}
			if vm.Disk.Controller != want || len(vm.Volumes) != 1 || vm.Volumes[0].Source != "data" || vm.Volumes[0].Controller != "nvme" || !vm.Volumes[0].ReadOnly {
				t.Fatalf("attachments = %+v, primary = %+v", vm.Volumes, vm.Disk)
			}
			output, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(output), "disk:") || !strings.Contains(string(output), "storage:") {
				t.Fatalf("unexpected YAML:\n%s", output)
			}
			loaded, err := decode("/tmp/normalized.yaml", output)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.VMs["node"].Disk != vm.Disk || !reflect.DeepEqual(loaded.VMs["node"].Volumes, vm.Volumes) {
				t.Fatalf("round trip changed attachments: %+v", loaded.VMs["node"])
			}
		})
	}
}

func TestDefaultAttachmentWithoutNamedVolumes(t *testing.T) {
	for _, field := range []string{"", "    volumes: {}\n", "    volumes:\n      default: {}\n", "    volumes:\n      default: {controller: nvme}\n", "    disk: {controller: nvme}\n"} {
		config, err := decode("/tmp/default.yaml", []byte("vms:\n  node:\n    image: base\n"+field))
		if err != nil {
			t.Fatal(err)
		}
		vm := config.VMs["node"]
		want := ""
		if strings.Contains(field, "nvme") {
			want = "nvme"
		}
		if vm.Disk.Controller != want || len(vm.Volumes) != 0 {
			t.Fatalf("primary became named volume: %+v", vm)
		}
		output, err := Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(output), "disk:") {
			t.Fatalf("legacy primary field emitted:\n%s", output)
		}
		loaded, err := decode("/tmp/normalized.yaml", output)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.VMs["node"].Disk != vm.Disk {
			t.Fatalf("primary controller lost:\n%s", output)
		}
	}
}

func TestVolumeMappingOrderDoesNotChangeAttachments(t *testing.T) {
	prefix := "version: '0.6'\nvolumes:\n  a: {size: 1GiB}\n  b: {size: 1GiB}\nvms:\n  node:\n    image: base\n    volumes:\n"
	var previous []VMVolumeConfig
	for _, entries := range []string{"      second: {source: b}\n      first: {source: a}\n", "      first: {source: a}\n      second: {source: b}\n"} {
		config, err := decode("/tmp/volumes.yaml", []byte(prefix+entries))
		if err != nil {
			t.Fatal(err)
		}
		current := config.VMs["node"].Volumes
		if previous != nil && !reflect.DeepEqual(previous, current) {
			t.Fatalf("mapping order changed attachments: %+v vs %+v", previous, current)
		}
		previous = current
	}
}

func TestLegacyVolumeListPreservesOrderAndDefaultNamedVolume(t *testing.T) {
	input := "version: '0.6'\nvolumes:\n  z: {size: 1GiB}\n  default: {size: 1GiB}\nvms:\n  node:\n    image: base\n    disk: {controller: nvme}\n    volumes:\n      - source: z\n      - source: default\n"
	config, err := decode("/tmp/legacy.yaml", []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	output, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decode("/tmp/normalized.yaml", output)
	if err != nil {
		t.Fatal(err)
	}
	vm := loaded.VMs["node"]
	if vm.Disk.Controller != "nvme" || len(vm.Volumes) != 2 || vm.Volumes[0].Source != "z" || vm.Volumes[1].Source != "default" {
		t.Fatalf("legacy attachments changed: %+v", vm)
	}
}

func TestDefaultAttachmentRejectsInvalidConfiguration(t *testing.T) {
	for _, test := range []struct{ field, want string }{
		{"    volumes: false\n", "line 4: volumes must be an attachment mapping or legacy list"},
		{"    volumes:\n      default: null\n", "line 5: disk attachment must be a mapping"},
		{"    volumes:\n      default: {source: data}\n", "field source not found"},
		{"    volumes:\n      default: {read_only: true}\n", "field read_only not found"},
		{"    volumes:\n      default: {controller: ''}\n", "line 5: controller must be a nonempty string"},
		{"    volumes:\n      default: {controller: bad}\n", "disk attachment controller is not supported\n  machine: node\n  attachment: primary disk\n  received controller: bad\n  supported controllers: virtio-blk-pci, nvme"},
		{"    disk: {}\n    volumes:\n      default: {}\n", "line 4: disk and volumes.default cannot both configure the primary attachment"},
		{"    volumes:\n      default: {}\n      default: {}\n", "line 6: duplicate volume attachment \"default\""},
		{"    volumes:\n      '': {}\n", "line 5: volume attachment name must be a non-empty local string without '/'"},
		{"    volumes:\n      data: {typo: true}\n", "field typo not found"},
		{"    volumes:\n      data: {}\n", "VM \"node\" has a volume without a source"},
	} {
		t.Run(test.field, func(t *testing.T) {
			input := "vms:\n  node:\n    image: base\n" + test.field
			if test.want == `VM "node" has a volume without a source` {
				input = "version: '0.6'\n" + input
			}
			_, err := decode("/tmp/default.yaml", []byte(input))
			if err == nil {
				t.Fatalf("expected error %q", test.want)
			}
			if strings.Contains(test.want, "not found") {
				if !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want field context %q", err, test.want)
				}
			} else if err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestDefaultAttachmentPreservesYAMLTypeError(t *testing.T) {
	_, err := decode("/tmp/default.yaml", []byte("vms:\n  node:\n    image: base\n    volumes:\n      default: {source: data}\n"))
	var typeError *yaml.TypeError
	if !errors.As(err, &typeError) {
		t.Fatalf("underlying YAML type error lost: %v", err)
	}
}
