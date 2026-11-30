// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestDMAAndFilesystemCapabilitiesShareAttachmentLifetime(t *testing.T) {
	var memory device.Memory
	var filesystem device.FileSystem
	registerTestSetup(t, func(s *Setup) error {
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
		if err := s.UseFilesystem(); err != nil {
			return err
		}
		if err := s.OnAttach(func() error {
			var err error
			filesystem, err = s.VMD().FS()
			return err
		}); err != nil {
			return err
		}
		return s.Attach()
	})
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := writeDMATestConfig(t, directory, true)
	instance, err := openDMA(path, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	file, err := filesystem.OpenFile("firmware", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("saved")); err != nil {
		t.Fatal(err)
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
	if err := memory.Read(0, nil); !errors.Is(err, ErrDMAUnavailable) {
		t.Fatalf("closed DMA: %v", err)
	}
	if _, err := file.Write([]byte("late")); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("closed filesystem handle: %v", err)
	}
}

type testDMA struct{ calls int }

func (d *testDMA) Read(uint64, []byte) error  { d.calls++; return nil }
func (d *testDMA) Write(uint64, []byte) error { d.calls++; return nil }

func TestDMALimitsAndClosedLifetime(t *testing.T) {
	backend := &testDMA{}
	memory := &dmaAccess{backend: backend}
	for _, transfer := range []func(uint64, []byte) error{memory.Read, memory.Write} {
		for _, request := range []struct {
			address uint64
			data    []byte
		}{
			{^uint64(0), make([]byte, 2)}, {0, make([]byte, device.MaxDMATransfer+1)},
		} {
			if err := transfer(request.address, request.data); err == nil || err.Error() != "device DMA transfer exceeds its size or address limit" {
				t.Fatalf("invalid transfer: %v", err)
			}
		}
		for _, request := range []struct {
			address uint64
			data    []byte
		}{
			{^uint64(0), []byte{1}}, {0, make([]byte, device.MaxDMATransfer)}, {^uint64(0), nil},
		} {
			if err := transfer(request.address, request.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if backend.calls != 6 {
		t.Fatalf("invalid requests reached backend: %d", backend.calls)
	}
	memory.closed.Store(true)
	for _, transfer := range []func(uint64, []byte) error{memory.Read, memory.Write} {
		if err := transfer(0, nil); !errors.Is(err, ErrDMAUnavailable) || err.Error() != "native device cannot access guest memory\n  system error: guest DMA is unavailable outside a live frontend callback" {
			t.Fatalf("closed DMA: %v", err)
		}
	}
	if backend.calls != 6 {
		t.Fatal("closed access reached frontend")
	}
}

func TestDMAFaultPreservesFrontendResult(t *testing.T) {
	err := dmaError(&DMAFault{Status: 8})
	var fault *DMAFault
	if !errors.Is(err, ErrDMATransfer) || !errors.As(err, &fault) || fault.Status != 8 || err.Error() != "native device cannot access guest memory\n  system error: PCI DMA transaction failed (frontend status 8)" {
		t.Fatalf("DMA result lost: %v", err)
	}
}

func writeDMATestConfig(t *testing.T, filesystem string, dma bool) string {
	t.Helper()
	data, err := json.Marshal(devicecore.Configuration{
		Configuration: transport.Configuration{Port: "left"}, Filesystem: filesystem,
		Interface: &device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}, BARs: []uint64{4096}, DMA: dma},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDMASetupCapabilityAndRevocation(t *testing.T) {
	path := writeDMATestConfig(t, "", true)
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "close", true: "setup failure"}[failure], func(t *testing.T) {
			var retained device.Memory
			var retainedHost device.Host
			cause := errors.New("setup failed")
			registerTestSetup(t, func(s *Setup) error {
				if s.Port() != "left" || len(s.Peers().List()) != 0 {
					t.Fatal("setup lost port or membership")
				}
				if err := basicSetup(s); err != nil {
					return err
				}
				if err := s.EnableDMA(); err != nil {
					return err
				}
				memory, err := s.Host().Memory()
				if err != nil {
					return err
				}
				retained, retainedHost = memory, s.Host()
				again, err := s.Host().Memory()
				if err != nil {
					return err
				}
				if again != memory {
					t.Fatal("Memory returned another capability")
				}
				if failure {
					return cause
				}
				return s.Attach()
			})
			backend := &testDMA{}
			i, err := openDMA(path, backend)
			if failure {
				if !errors.Is(err, cause) {
					t.Fatalf("setup error lost: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err := i.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if retained == nil {
				t.Fatal("DMA capability missing")
			}
			if memory, err := retainedHost.Memory(); memory != nil || !errors.Is(err, ErrDMAUnavailable) {
				t.Fatalf("retained host allowed memory acquisition: %v", err)
			}
			if err := retained.Read(0, []byte{0}); !errors.Is(err, ErrDMAUnavailable) {
				t.Fatalf("retained capability was not revoked: %v", err)
			}
			if backend.calls != 0 {
				t.Fatal("revoked DMA reached frontend")
			}
		})
	}
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		memory, err := s.Host().Memory()
		if memory != nil || !errors.Is(err, ErrDMADisabled) || err.Error() != "native device cannot access guest memory\n  hint: call EnableDMA in this port's setup and use a frontend with DMA support" {
			t.Fatalf("undeclared DMA capability: memory=%v error=%v", memory, err)
		}
		return s.Attach()
	})
	i, err := open(writeDMATestConfig(t, "", false))
	if err != nil {
		t.Fatal(err)
	}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
}
