// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicecore

import (
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
	"syscall"
	"unsafe"
)

const networkQueueDepth = 256
const maxNetworkFrame = 65536

type networkEndpoint struct {
	txMu        sync.Mutex // serialize consuming admission with close
	file        *os.File
	notifier    device.Notifier
	tx, rx      chan []byte
	errors      chan error
	stop        chan struct{}
	workers     sync.WaitGroup
	failed      atomic.Bool
	invalidRX   atomic.Uint64
	resetRX     atomic.Uint64
	resetTX     atomic.Uint64
	writeDrops  atomic.Uint64
	txAccepted  atomic.Uint64
	txDelivered atomic.Uint64
	rxAccepted  atomic.Uint64
	rxDelivered atomic.Uint64
	once        sync.Once
	closeErr    error
}

func networkError(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Cause: cause}
}

func (s *services) Network(n device.Notifier) (device.PacketNetwork, error) {
	if s.network != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device network is already open"}
	}
	if s.networkFD == 0 {
		return nil, nil
	}
	// This is a daemon-inherited TAP, not a pathname supplied by a device.
	var features uint32
	// #nosec G103 -- TUNGETFEATURES writes one uint32 to this audited ioctl buffer.
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(s.networkFD), syscall.TUNGETFEATURES, uintptr(unsafe.Pointer(&features))); errno != 0 {
		return nil, networkError("device network descriptor is not a TAP", errno)
	}
	endpoint, err := openNetworkEndpoint(s.networkFD, n)
	if err != nil {
		return nil, err
	}
	s.network = endpoint
	s.networkFD = 0
	return endpoint, nil
}

func openNetworkEndpoint(fd int, n device.Notifier) (*networkEndpoint, error) {
	if n == nil {
		return nil, networkError("device network requires event notifications", nil)
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		return nil, networkError("device network cannot become nonblocking", err)
	}
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "device-uplink")
	if f == nil {
		return nil, networkError("device network descriptor is invalid", nil)
	}
	e := &networkEndpoint{file: f, notifier: n, tx: make(chan []byte, 512), rx: make(chan []byte, networkQueueDepth), errors: make(chan error, 1), stop: make(chan struct{})}
	e.workers.Add(2)
	go e.read()
	go e.write()
	return e, nil
}

func (e *networkEndpoint) Errors() <-chan error { return e.errors }
func (e *networkEndpoint) TryTransmit(frame []byte) bool {
	return e.TransmitResult(frame) == device.SendQueued
}
func (e *networkEndpoint) TransmitResult(frame []byte) device.SendResult {
	if len(frame) < 14 || len(frame) > maxNetworkFrame {
		return device.SendInvalid
	}
	owned := device.AcquirePacket(len(frame))
	copy(owned, frame)
	return e.TransmitConsume(owned)
}

// TransmitConsume transfers the frame to the writer or releases it on rejection.
func (e *networkEndpoint) TransmitConsume(frame []byte) (result device.SendResult) {
	e.txMu.Lock()
	defer e.txMu.Unlock()
	defer func() {
		if result != device.SendQueued {
			device.ReleasePacketConsume(frame)
		}
	}()
	if len(frame) < 14 || len(frame) > maxNetworkFrame {
		return device.SendInvalid
	}
	if e.failed.Load() {
		return device.SendDisconnected
	}
	select {
	case <-e.stop:
		return device.SendDisconnected
	default:
	}
	select {
	case e.tx <- frame:
		e.txAccepted.Add(1)
		return device.SendQueued
	default:
		return device.SendFull
	}
}

func (e *networkEndpoint) TryReceive() ([]byte, bool) {
	select {
	case frame := <-e.rx:
		e.rxDelivered.Add(1)
		return frame, true
	default:
		return nil, false
	}
}
func (e *networkEndpoint) fail(err error) {
	select {
	case <-e.stop:
		return
	default:
	}
	if e.failed.CompareAndSwap(false, true) {
		e.errors <- networkError("device network stopped", err)
		e.notifier.Notify()
	}
}
func (e *networkEndpoint) read() {
	defer e.workers.Done()
	for {
		buffer := device.AcquirePacket(maxNetworkFrame)
		n, err := e.file.Read(buffer)
		if err != nil {
			device.ReleasePacketConsume(buffer)
			e.fail(err)
			return
		}
		if n < 14 {
			device.ReleasePacketConsume(buffer)
			e.invalidRX.Add(1)
			continue
		}
		select {
		case e.rx <- buffer[:n]:
			e.rxAccepted.Add(1)
			e.notifier.Notify()
		case <-e.stop:
			device.ReleasePacketConsume(buffer)
			return
		}
	}
}
func (e *networkEndpoint) write() {
	defer e.workers.Done()
	for {
		select {
		case <-e.stop:
			return
		case frame := <-e.tx:
			e.notifier.Notify() // queue capacity became available
			size := len(frame)
			n, err := e.file.Write(frame)
			device.ReleasePacketConsume(frame)
			if err != nil {
				e.writeDrops.Add(1)
				e.fail(err)
				return
			}
			if n != size {
				e.writeDrops.Add(1)
				e.fail(io.ErrShortWrite)
				return
			}
			e.txDelivered.Add(1)
		}
	}
}
func (e *networkEndpoint) Close() error {
	e.once.Do(func() {
		e.txMu.Lock()
		close(e.stop)
		e.txMu.Unlock()
		if err := e.file.Close(); err != nil {
			e.closeErr = networkError("device network cannot close", err)
		}
		e.workers.Wait()
		e.Reset()
		select {
		case err := <-e.errors:
			e.closeErr = errors.Join(e.closeErr, err)
		default:
		}
	})
	return e.closeErr
}

func (s *services) closeNetwork() error {
	if s.network != nil {
		return s.network.Close()
	}
	if s.networkFD != 0 {
		fd := s.networkFD
		s.networkFD = 0
		if err := syscall.Close(fd); err != nil {
			return networkError("device network cannot close", err)
		}
	}
	return nil
}

func (e *networkEndpoint) Reset() {
	// Snapshot the queue lengths so reset remains bounded under incoming traffic.
	for range len(e.rx) {
		select {
		case frame := <-e.rx:
			device.ReleasePacketConsume(frame)
			e.resetRX.Add(1)
		default:
		}
	}
	for range len(e.tx) {
		select {
		case frame := <-e.tx:
			device.ReleasePacketConsume(frame)
			e.resetTX.Add(1)
		default:
		}
	}
	e.notifier.Notify()
}

func (e *networkEndpoint) PacketStatistics() map[string]uint64 {
	return map[string]uint64{"rx_capacity": uint64(cap(e.rx)), "tx_capacity": uint64(cap(e.tx)), "rx_depth": uint64(len(e.rx)), "tx_depth": uint64(len(e.tx)), "tx_accepted": e.txAccepted.Load(), "tx_delivered": e.txDelivered.Load(), "rx_accepted": e.rxAccepted.Load(), "rx_delivered": e.rxDelivered.Load(), "rx_invalid_frame_drops": e.invalidRX.Load(), "rx_reset_drops": e.resetRX.Load(), "tx_reset_drops": e.resetTX.Load(), "tx_write_drops": e.writeDrops.Load()}
}
