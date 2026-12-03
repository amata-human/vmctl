// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestDescriptorHasIndependentPortInterfaces(t *testing.T) {
	const manifest = `{"abi":2,"name":"split","ports":{
		"client":{"pci":{"vendor_id":4660,"device_id":4592,"class_id":512,"revision":1},"bars":[4096],"dma":true},
		"server":{"pci":{"vendor_id":4660,"device_id":4593,"class_id":2176,"revision":2},"bars":[8192,4096]}
	}}`
	var descriptor domain.DeviceDescriptor
	if err := json.Unmarshal([]byte(manifest), &descriptor); err != nil {
		t.Fatal(err)
	}
	if err := deviceartifact.ValidateDescriptor(descriptor); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(manifest), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("port interfaces changed: got %s", encoded)
	}
}

func TestPCIInterfaceValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		pci  device.PCIIdentity
		bars []uint64
		want string
	}{
		{"one", device.PCIIdentity{VendorID: 1, DeviceID: 2}, []uint64{4096}, ""},
		{"six", device.PCIIdentity{VendorID: 1, DeviceID: 2, ClassID: 0xffff, Revision: 255}, []uint64{4096, 8192, 16384, 32768, 65536, 1 << 30}, ""},
		{"vendor", device.PCIIdentity{DeviceID: 2}, []uint64{4096}, "device PCI interface requires nonzero vendor/device IDs and one to six memory BARs"},
		{"device", device.PCIIdentity{VendorID: 1}, []uint64{4096}, "device PCI interface requires nonzero vendor/device IDs and one to six memory BARs"},
		{"empty", device.PCIIdentity{VendorID: 1, DeviceID: 2}, nil, "device PCI interface requires nonzero vendor/device IDs and one to six memory BARs"},
		{"seven", device.PCIIdentity{VendorID: 1, DeviceID: 2}, []uint64{4096, 4096, 4096, 4096, 4096, 4096, 4096}, "device PCI interface requires nonzero vendor/device IDs and one to six memory BARs"},
		{"gap", device.PCIIdentity{VendorID: 1, DeviceID: 2}, []uint64{4096, 0, 4096}, "device memory BAR size must be a power of two from 4 KiB to 1 GiB"},
		{"small", device.PCIIdentity{VendorID: 1, DeviceID: 2}, []uint64{2048}, "device memory BAR size must be a power of two from 4 KiB to 1 GiB"},
		{"large", device.PCIIdentity{VendorID: 1, DeviceID: 2}, []uint64{1 << 31}, "device memory BAR size must be a power of two from 4 KiB to 1 GiB"},
		{"alignment", device.PCIIdentity{VendorID: 1, DeviceID: 2}, []uint64{4096, 12288}, "device memory BAR size must be a power of two from 4 KiB to 1 GiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := deviceartifact.ValidatePCIInterface(device.PCIInterface{PCI: tc.pci, BARs: tc.bars})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error=%v, want %s", err, tc.want)
			}
		})
	}
}

func TestInvalidPortDiagnosticIsDeterministic(t *testing.T) {
	d := domain.DeviceDescriptor{ABI: 2, Name: "invalid", Ports: map[string]device.PCIInterface{"z": {}, "a": {}}}
	want := "device port interface is invalid\n  port: a\n  system error: device PCI interface requires nonzero vendor/device IDs and one to six memory BARs"
	if err := deviceartifact.ValidateDescriptor(d); err == nil || err.Error() != want {
		t.Fatalf("error=%v, want %s", err, want)
	}
}

func TestReleaseRequiresMatchingPortInterfaces(t *testing.T) {
	for _, field := range []string{"vendor", "device", "class", "revision", "size", "count", "port", "filesystem", "dma", "events", "no_intx", "msix", "pci_vendor", "pci_vpd", "ready", "sriov", "vf_count", "vf_id", "vf_dynamic"} {
		t.Run(field, func(t *testing.T) {
			a, b := fixture(t).Metadata, fixture(t).Metadata
			b.Platform.Architecture, b.Platform.Variant = "arm64", "v8"
			if !deviceartifact.CompatibleRelease(a, b) {
				t.Fatal("equivalent interfaces rejected")
			}
			if field == "vf_count" || field == "vf_id" || field == "vf_dynamic" {
				for _, metadata := range []*deviceartifact.Metadata{&a, &b} {
					iface := metadata.Device.Ports["left"]
					iface.DMA, iface.NoINTx, iface.MSIXVectors = true, true, 2
					iface.SRIOV = &device.SRIOV{TotalVFs: 2, DeviceID: 3}
					metadata.Device.Ports["left"] = iface
				}
				if !deviceartifact.CompatibleRelease(a, b) {
					t.Fatal("equivalent SR-IOV rejected")
				}
			}
			p := b.Device.Ports["left"]
			switch field {
			case "filesystem":
				b.Device.Filesystem = true
			case "no_intx":
				p.NoINTx = true
			case "msix":
				p.NoINTx, p.MSIXVectors = true, 8

			case "pci_vendor":
				p.PCIVendorBytes = 24
			case "pci_vpd":
				p.PCIVPDBytes = 256

			case "ready":
				p.DeferredReady = true
			case "sriov":
				p.DMA, p.NoINTx, p.MSIXVectors = true, true, 2
				p.SRIOV = &device.SRIOV{TotalVFs: 2, DeviceID: 3}
			case "vf_count":
				p.SRIOV.TotalVFs++
			case "vf_id":
				p.SRIOV.DeviceID++
			case "vf_dynamic":
				p.SRIOV.Dynamic = true
			case "dma":
				p.DMA = true
			case "events":
				p.Events = true
			case "vendor":
				p.PCI.VendorID++
			case "device":
				p.PCI.DeviceID++
			case "class":
				p.PCI.ClassID++
			case "revision":
				p.PCI.Revision--
			case "size":
				p.BARs[0] *= 2
			case "count":
				p.BARs = append(p.BARs, 4096)
			case "port":
				delete(b.Device.Ports, "right")
				b.Device.Ports["other"] = p
			}
			b.Device.Ports["left"] = p
			if deviceartifact.CompatibleRelease(a, b) {
				t.Fatal("mismatched interfaces accepted")
			}
		})
	}
}

func TestReleaseRequiresMatchingI2CTargets(t *testing.T) {
	a, b := fixture(t).Metadata, fixture(t).Metadata
	b.Platform.Architecture, b.Platform.Variant = "arm64", "v8"
	a.Device.Ports["left"] = device.PCIInterface{I2C: &device.I2CTarget{Bus: 2, Address: 0x50}}
	for _, tc := range []struct {
		name       string
		target     *device.I2CTarget
		compatible bool
	}{
		{"same placement", &device.I2CTarget{Bus: 2, Address: 0x50}, true},
		{"different bus", &device.I2CTarget{Bus: 3, Address: 0x50}, false},
		{"different address", &device.I2CTarget{Bus: 2, Address: 0x51}, false},
		{"missing target", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.Device.Ports["left"] = device.PCIInterface{I2C: tc.target}
			if got := deviceartifact.CompatibleRelease(a, b); got != tc.compatible {
				t.Fatalf("CompatibleRelease = %v, want %v", got, tc.compatible)
			}
		})
	}
}

func TestMetadataRejectsUnknownPCIFields(t *testing.T) {
	b := fixture(t)
	var raw map[string]any
	if err := json.Unmarshal(b.Config, &raw); err != nil {
		t.Fatal(err)
	}
	ports := raw["device"].(map[string]any)["ports"].(map[string]any)
	ports["left"].(map[string]any)["pci"].(map[string]any)["unknown"] = true
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := "device package metadata is invalid\n  system error: json: unknown field \"unknown\""
	if _, err := deviceartifact.Decode(data); err == nil || err.Error() != want {
		t.Fatalf("error=%v, want %s", err, want)
	}
}
