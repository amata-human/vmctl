// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// ErrDMAUnavailable identifies access outside a live frontend callback.
var ErrDMAUnavailable = errors.New("guest DMA is unavailable outside a live frontend callback")

// ErrDMADisabled identifies a port opened without a DMA-capable frontend.
var ErrDMADisabled = errors.New("DMA is not enabled for this attachment")

// ErrDMATransfer identifies a rejected PCI DMA transaction.
var ErrDMATransfer = errors.New("PCI DMA transaction failed")

// DMAFault preserves the frontend's transfer result. Status 1 rejects an
// invalid transfer; QEMU MemTxResult flags occupy bits 2 and above.
type DMAFault struct{ Status uint32 }

func (e *DMAFault) Error() string {
	return fmt.Sprintf("PCI DMA transaction failed (frontend status %d)", e.Status)
}
func (e *DMAFault) Unwrap() error { return ErrDMATransfer }

type dmaAccess struct {
	backend device.Memory
	closed  atomic.Bool
}

type attachmentHost struct {
	memory   *dmaAccess
	notifier device.Notifier
}

func (h *attachmentHost) Memory() (device.Memory, error) {
	if h.memory.closed.Load() {
		return nil, dmaError(ErrDMAUnavailable)
	}
	if h.memory.backend == nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable,
			Summary: "native device cannot access guest memory", Cause: ErrDMADisabled,
			Hint: "call EnableDMA in this port's setup and use a frontend with DMA support"}
	}
	return h.memory, nil
}

func (d *dmaAccess) transfer(address uint64, data []byte, write bool) error {
	if d.closed.Load() {
		return dmaError(ErrDMAUnavailable)
	}
	length := uint64(len(data))
	if length > device.MaxDMATransfer || (length > 0 && address > ^uint64(0)-(length-1)) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device DMA transfer exceeds its size or address limit"}
	}
	if write {
		return d.backend.Write(address, data)
	}
	return d.backend.Read(address, data)
}

func (d *dmaAccess) Read(address uint64, data []byte) error  { return d.transfer(address, data, false) }
func (d *dmaAccess) Write(address uint64, data []byte) error { return d.transfer(address, data, true) }

func dmaError(cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device cannot access guest memory", Cause: cause}
}
