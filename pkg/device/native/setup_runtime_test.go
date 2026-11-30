// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestSetupStartsFilesystemWorkerOnlyAfterDescriptorValidation(t *testing.T) {
	started, stopped := 0, 0
	var retained device.FileSystem
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.UseFilesystem(); err != nil {
			return err
		}
		var done chan error
		if err := s.OnClose(func() error {
			if done == nil {
				return nil
			}
			stopped++
			return <-done
		}); err != nil {
			return err
		}
		if err := s.OnAttach(func() error {
			filesystem, err := s.VMD().FS()
			if err != nil {
				return err
			}
			started++
			retained = filesystem
			done = make(chan error, 1)
			go func() {
				file, err := filesystem.OpenFile("firmware", os.O_CREATE|os.O_WRONLY, 0600)
				if err != nil {
					done <- err
					return
				}
				_, writeErr := file.Write([]byte("saved"))
				done <- errors.Join(writeErr, file.Sync(), file.Close())
			}()
			return nil
		}); err != nil {
			return err
		}
		return s.Attach()
	})
	var metadata bytes.Buffer
	if err := WriteDescriptor(&metadata); err != nil {
		t.Fatal(err)
	}
	var descriptor domain.DeviceDescriptor
	if err := json.Unmarshal(metadata.Bytes(), &descriptor); err != nil {
		t.Fatal(err)
	}
	if !descriptor.Filesystem || started != 0 || stopped != 0 {
		t.Fatalf("metadata started runtime work: filesystem=%t starts=%d stops=%d", descriptor.Filesystem, started, stopped)
	}
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "launch.json")
	endpoint := descriptor.Ports["left"]
	writeConfig := func() {
		t.Helper()
		data, err := json.Marshal(devicecore.Configuration{Configuration: transport.Configuration{Port: "left"}, Interface: &endpoint, Filesystem: directory})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	endpoint.PCI.DeviceID++
	writeConfig()
	if _, err := open(path); err == nil || started != 0 {
		t.Fatalf("descriptor mismatch started worker: %v, starts=%d", err, started)
	}
	endpoint.PCI.DeviceID--
	writeConfig()
	instance, err := open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
	if started != 1 || stopped != 1 {
		t.Fatalf("runtime lifetime: starts=%d stops=%d", started, stopped)
	}
	data, err := os.ReadFile(filepath.Join(directory, "firmware"))
	if err != nil || string(data) != "saved" {
		t.Fatalf("worker did not finish before revocation: %q, %v", data, err)
	}
	if _, err := retained.Open("firmware"); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("filesystem outlived attachment: %v", err)
	}
}

func TestAttachFailureClosesModelAndRevokesDMA(t *testing.T) {
	cause := errors.New("start failed")
	var memory device.Memory
	closed := 0
	d := definition{name: "test", ports: []string{"left", "right"}, setup: func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.EnableDMA(); err != nil {
			return err
		}
		var err error
		memory, err = s.Host().Memory()
		if err != nil {
			return err
		}
		if err := s.OnClose(func() error { closed++; return nil }); err != nil {
			return err
		}
		if err := s.OnAttach(func() error { return cause }); err != nil {
			return err
		}
		return s.Attach()
	}}
	expected := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}, BARs: []uint64{4096}, DMA: true}
	if _, err := d.openDMA("left", metadataPeers{}, &expected, &testDMA{}); !errors.Is(err, cause) || closed != 1 {
		t.Fatalf("attach failure: %v, close count=%d", err, closed)
	}
	if err := memory.Read(0, nil); !errors.Is(err, ErrDMAUnavailable) {
		t.Fatalf("failed attachment retained DMA: %v", err)
	}
}

func TestChipSetupHasNoNativeRuntime(t *testing.T) {
	m, err := configure("chip", metadataPeers{}, func(s *Setup) error { return s.AttachChip() })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	}()
	if !m.description().Chip {
		t.Fatal("chip declaration lost")
	}
	m.Reset() // Metadata has no PCI reset handler.
	d := definition{name: "power", ports: []string{"host", "chip"}, setup: func(s *Setup) error { return s.AttachChip() }}
	iface := m.description()
	if _, err := d.openDMA("chip", metadataPeers{}, &iface, nil); err == nil || err.Error() != "chip power port has no PCI frontend" {
		t.Fatal(err)
	}
}
