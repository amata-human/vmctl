// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package native

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestOpenUSBServicesRequiresSelectedTransport(t *testing.T) {
	for _, selected := range []bool{false, true} {
		value := "false"
		if selected {
			value = "true"
		}
		path := filepath.Join(t.TempDir(), "launch.json")
		if err := os.WriteFile(path, []byte(`{"port":"host","interface":{"usb_endpoint":true,"usb_parameter":"use_usb","pci":{"vendor_id":1,"device_id":2},"bars":[4096]},"parameters":{"use_usb":"`+value+`"}}`), 0600); err != nil {
			t.Fatal(err)
		}
		started := false
		grants, err := OpenUSBServices(path, func(port string, _ device.Peers, _ device.VMD, params map[string]string) error {
			started = true
			if port != "host" || params["use_usb"] != "true" {
				t.Fatal("incorrect USB attachment configuration")
			}
			return nil
		})
		if started != selected || (err == nil) != selected {
			t.Fatalf("selected %v, started %v, error %v", selected, started, err)
		}
		if grants != nil {
			if err := grants.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
