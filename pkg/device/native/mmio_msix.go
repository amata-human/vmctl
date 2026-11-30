// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "github.com/NVIDIA/vmctl/pkg/device"

func collectMSIX(model device.Model, pending []uint64) {
	clear(pending)
	if m, ok := model.(device.MSIXWordModel); ok {
		for word := range pending {
			pending[word] = m.MSIXPendingWord(uint32(word))
		}
	} else if m, ok := model.(device.MSIXModel); ok && len(pending) != 0 {
		pending[0] = m.MSIXPending()
	}
}

func (i *deviceInstance) readMSIX(bar uint32, offset uint64, size uint32, pending []uint64) uint64 {
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	value := i.Read(bar, offset, size)
	collectMSIX(i.Model, pending)
	return value
}

func (i *deviceInstance) writeMSIX(bar uint32, offset, value uint64, size uint32, pending []uint64) {
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	i.Write(bar, offset, value, size)
	collectMSIX(i.Model, pending)
}
