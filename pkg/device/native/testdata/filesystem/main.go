// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync/atomic"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

type model struct {
	value atomic.Uint64
	stop  chan struct{}
	done  chan struct{}
}

func (m *model) Read(uint32, uint64, uint32) uint64 { return m.value.Load() }
func (*model) Write(uint32, uint64, uint64, uint32) {}
func (*model) Reset()                               {}
func (*model) IRQ() bool                            { return false }
func (m *model) Close() error {
	if m.stop == nil {
		return nil
	}
	close(m.stop)
	<-m.done
	return nil
}

func (m *model) run(files device.FileSystem) (returnErr error) {
	f, err := files.OpenFile("counter", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, f.Close()) }()
	var data [8]byte
	n, err := f.ReadAt(data[:], 0)
	if err != nil && !(n == 0 && errors.Is(err, io.EOF)) {
		return fmt.Errorf("read saved counter: %w", err)
	}
	if n != 0 && n != len(data) {
		return fmt.Errorf("invalid saved counter length: %d", n)
	}
	value := binary.LittleEndian.Uint64(data[:]) + 1
	binary.LittleEndian.PutUint64(data[:], value)
	if _, err := f.WriteAt(data[:], 0); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := files.Sync("."); err != nil {
		return err
	}
	m.value.Store(value)
	<-m.stop
	return nil
}

func setup(s *native.Setup) error {
	m := &model{}
	if err := s.UseFilesystem(); err != nil {
		return err
	}
	if err := s.OnClose(m.Close); err != nil {
		return err
	}
	if err := s.OnAttach(func() error {
		files, err := s.VMD().FS()
		if err != nil {
			return err
		}
		m.stop, m.done = make(chan struct{}), make(chan struct{})
		go func() {
			defer close(m.done)
			// This worker entry point owns terminal reporting. Waiting until
			// OnClose would hide initialization failures for the VM's lifetime.
			if err := m.run(files); err != nil {
				log.New(os.Stderr, "", 0).Print(&diagnostic.Error{
					Code: diagnostic.CodeUnavailable, Summary: "native device worker failed",
					Fields: []diagnostic.Field{{Label: "device", Value: "filesystem-test"}, {Label: "port", Value: s.Port()}},
					Cause:  err,
				})
			}
		}()
		return nil
	}); err != nil {
		return err
	}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(offset uint64, size uint32) uint64 { return m.Read(0, offset, size) }, nil); err != nil {
		return err
	}
	if err := s.NoInterrupts(); err != nil {
		return err
	}
	if err := s.OnReset(m.Reset); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("filesystem-test", []string{"host", "dpu"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
