// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"encoding/binary"

	"github.com/NVIDIA/vmctl/pkg/device"
)

// copyTX acquires exclusive storage for a queued message. It never hands the
// caller's slice to the asynchronous writer. Cache capacity equals queue capacity.
func (l *Link) copyTX(data []byte) []byte {
	var dst []byte
	select {
	case dst = <-l.txBuffers:
	default:
	}
	if cap(dst) < len(data) {
		dst = make([]byte, len(data))
	} else {
		dst = dst[:len(data)]
	}
	copy(dst, data)
	return dst
}

// releaseTX runs only after copying into the write buffer, rejecting admission,
// or discarding queued messages after the session's reader and writer exit.
// A nil cache (manually constructed test links) simply lets storage be collected.
func (l *Link) releaseTX(data []byte) {
	if cap(data) == 0 || cap(data) > MaxMessage {
		device.ReleasePacketConsume(data)
		return
	}
	select {
	case l.txBuffers <- data[:0]:
	default:
		device.ReleasePacketConsume(data)
	}
}

func (l *Link) discardTX() {
	for {
		select {
		case data := <-l.tx:
			l.releaseTX(data)
		default:
			return
		}
	}
}

// prepareTX copies into writer-owned storage before returning the queued buffer.
// The writer reuses dst only after the synchronous connection Write returns.
func (l *Link) prepareTX(dst, data []byte) []byte {
	size := 4 + len(data)
	if cap(dst) < size {
		dst = make([]byte, size)
	} else {
		dst = dst[:size]
	}
	binary.BigEndian.PutUint32(dst, uint32(len(data))) // #nosec G115 -- TrySend bounds every queued message by MaxMessage.
	copy(dst[4:], data)
	l.releaseTX(data)
	return dst
}
