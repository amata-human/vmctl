// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinespec"
)

func TestDiskModelStackRoundTripAndRecreation(t *testing.T) {
	for _, model := range []string{"", "virtio-blk-pci", "nvme"} {
		t.Run(model, func(t *testing.T) {
			field := ""
			if model != "" {
				field = "    disk:\n      controller: " + model + "\n"
			}
			config, err := decode("/tmp/disk-model.yaml", []byte("version: \"0.6\"\nvms:\n  dpu:\n    image: base\n"+field))
			if err != nil {
				t.Fatal(err)
			}
			data, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := decode("/tmp/normalized.yaml", data)
			if err != nil || loaded.VMs["dpu"].Disk.Controller != model {
				t.Fatalf("round trip model = %q, error = %v", loaded.VMs["dpu"].Disk.Controller, err)
			}
			if domain.EffectiveDiskController(model) == "" {
				t.Fatal("missing effective disk model")
			}
		})
	}
	if effect := stackDiffEffectForMachineField(machinespec.FieldDiskController); effect != stackDiffRecreate {
		t.Fatalf("disk change effect = %q, want recreation", effect)
	}
}

func TestDiskModelStackRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{"bogus", "true", "42", "null", "''", "[]", "{}", "' nvme'", "'nvme,drive=other'"} {
		t.Run(value, func(t *testing.T) {
			_, err := decode("/tmp/disk-model.yaml", []byte("vms:\n  dpu:\n    image: base\n    disk:\n      controller: "+value+"\n"))
			if err == nil {
				t.Fatal("invalid disk model accepted")
			}
			if !strings.Contains(err.Error(), "controller") && !strings.Contains(err.Error(), "disk") {
				t.Fatalf("error does not identify disk model: %v", err)
			}
		})
	}
}

func TestVolumeAttachmentControllerRoundTrip(t *testing.T) {
	for _, controller := range []string{"", "virtio-blk-pci", "nvme"} {
		t.Run(controller, func(t *testing.T) {
			field := ""
			if controller != "" {
				field = "        controller: " + controller + "\n"
			}
			data := []byte("version: \"0.6\"\nvolumes:\n  data:\n    size: 20GiB\nvms:\n  node:\n    image: base\n    volumes:\n      - source: data\n" + field)
			config, err := decode("/tmp/attachments.yaml", data)
			if err != nil {
				t.Fatal(err)
			}
			normalized, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := decode("/tmp/normalized.yaml", normalized)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.VMs["node"].Volumes[0].Controller != controller {
				t.Fatal("attachment controller lost")
			}
		})
	}
}

func TestVolumeAttachmentControllerRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{"bogus", "true", "42", "null", "''", "[]", "{}", "' nvme'", "'nvme,drive=other'"} {
		t.Run(value, func(t *testing.T) {
			_, err := decode("/tmp/attachments.yaml", []byte("version: \"0.6\"\nvolumes:\n  data:\n    size: 20GiB\nvms:\n  node:\n    image: base\n    volumes:\n      - source: data\n        controller: "+value+"\n"))
			if err == nil || !strings.Contains(err.Error(), "controller") {
				t.Fatalf("invalid controller error = %v", err)
			}
		})
	}
}

func TestControllerBelongsToAttachmentNotVolume(t *testing.T) {
	for _, data := range []string{
		"version: \"0.6\"\nvolumes:\n  data:\n    size: 20GiB\n    controller: nvme\nvms:\n  node:\n    image: base\n",
		"vms:\n  node:\n    image: base\n    disk_model: nvme\n",
		"vms:\n  node:\n    image: base\n    disk: nvme\n",
		"vms:\n  node:\n    image: base\n    disk: null\n",
		"vms:\n  node:\n    image: base\n    disk: {controller: nvme, typo: true}\n",
	} {
		if _, err := decode("/tmp/attachments.yaml", []byte(data)); err == nil {
			t.Fatalf("invalid attachment shape accepted: %s", data)
		}
	}
}

func TestDiskAttachmentDiagnostics(t *testing.T) {
	for _, test := range []struct{ name, fields, want string }{
		{"scalar disk", "    disk: nvme\n", "line 4: disk must be an attachment mapping"},
		{"null disk", "    disk: null\n", "line 4: disk must be an attachment mapping"},
		{"empty controller", "    disk:\n      controller: ''\n", "line 5: controller must be a nonempty string"},
		{"null controller", "    disk:\n      controller: null\n", "line 5: field \"controller\" must be a string"},
		{"unsupported controller", "    disk:\n      controller: bad\n", "disk attachment controller is not supported\n  machine: node\n  attachment: primary disk\n  received controller: bad\n  supported controllers: virtio-blk-pci, nvme"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := decode("/tmp/attachments.yaml", []byte("vms:\n  node:\n    image: base\n"+test.fields))
			if err == nil || err.Error() != test.want {
				t.Fatalf("error=%v, want %q", err, test.want)
			}
		})
	}
}
