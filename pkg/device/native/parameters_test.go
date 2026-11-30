// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"encoding/json"
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeParametersReachEveryAttachment(t *testing.T) {
	var observed []string
	registerTestSetup(t, func(s *Setup) error {
		if value, ok := s.Parameter("mac"); ok {
			observed = append(observed, value)
		}
		if _, ok := s.Parameter("missing"); ok {
			t.Fatal("missing parameter present")
		}
		if err := basicSetup(s); err != nil {
			return err
		}
		return s.Attach()
	})
	var b bytes.Buffer
	if err := WriteDescriptor(&b); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 0 {
		t.Fatal("metadata received instance parameters")
	}
	var d domain.DeviceDescriptor
	if err := json.Unmarshal(b.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"left", "right"} {
		endpoint := d.Ports[port]
		c := devicecore.Configuration{Configuration: transport.Configuration{Port: port}, Interface: &endpoint, Parameters: map[string]string{"mac": "02:00:00:01:00:02"}}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "launch.json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		instance, err := open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := instance.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if len(observed) != 2 || observed[0] != observed[1] || observed[0] != "02:00:00:01:00:02" {
		t.Fatalf("parameters: %v", observed)
	}
}
func TestParameterSnapshotDoesNotAliasCaller(t *testing.T) {
	values := map[string]string{"mac": "original"}
	m, err := configureEvents("left", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		return s.Attach()
	}, nil, nil, nil, values)
	if err != nil {
		t.Fatal(err)
	}
	values["mac"] = "changed"
	if value, ok := m.Parameter("mac"); !ok || value != "original" {
		t.Fatal("mutable parameters escaped")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVirtualFunctionInheritsParameters(t *testing.T) {
	values := map[string]string{"mac": "02:00:00:01:00:02"}
	configure := func(s *Setup, id uint16) error {
		if err := s.OnReset(func() {}); err != nil {
			return err
		}
		if err := s.EnableDMA(); err != nil {
			return err
		}
		if err := s.MSIX(1, func() uint64 { return 0 }); err != nil {
			return err
		}
		if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: id}); err != nil {
			return err
		}
		return s.BAR(4096, func(uint64, uint32) uint64 { return 0 }, nil)
	}
	var received string
	pf, err := configureEvents("host", metadataPeers{}, func(s *Setup) error {
		if err := configure(s, 2); err != nil {
			return err
		}
		if err := s.SRIOV(1, 3, func(vf *Setup, _ uint16) error {
			received, _ = vf.Parameter("mac")
			if err := configure(vf, 3); err != nil {
				return err
			}
			return vf.Attach()
		}); err != nil {
			return err
		}
		return s.Attach()
	}, &testDMA{}, nil, nil, values)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := pf.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := pf.OpenVFEvents(0, &testDMA{}, nil); err != nil {
		t.Fatal(err)
	}
	if received != values["mac"] {
		t.Fatal("VF lost shared parameter")
	}
}
