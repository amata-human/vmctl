// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package sparsefile writes byte streams while retaining large zero-filled
// ranges as filesystem holes.
package sparsefile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

const scanBlockSize = 64 << 10

var errWriterFinished = errors.New("sparse file writer is already finished")

// Writer writes the complete logical byte stream to a regular file while
// seeking over zero-filled ranges so supporting filesystems can retain them as
// sparse holes. The caller owns synchronization and closure of destination.
type Writer struct {
	destination *os.File
	zeros       []byte
	logicalSize int64
	pendingZero int64
	finished    bool
}

// NewWriter returns a sparse-aware writer for destination. Destination must be
// a newly created regular file positioned at offset zero.
func NewWriter(destination *os.File) *Writer {
	return &Writer{destination: destination}
}

// Write implements io.Writer. Zero-filled runs are represented by advancing
// the destination offset; all other runs are written verbatim.
func (w *Writer) Write(payload []byte) (int, error) {
	if w.finished {
		return 0, errWriterFinished
	}
	if len(payload) == 0 {
		return 0, nil
	}
	if len(w.zeros) < min(len(payload), scanBlockSize) {
		w.zeros = make([]byte, min(len(payload), scanBlockSize))
	}

	consumed := 0
	for consumed < len(payload) {
		firstEnd := min(consumed+scanBlockSize, len(payload))
		zeroRun := w.isZero(payload[consumed:firstEnd])
		runEnd := firstEnd
		for runEnd < len(payload) {
			nextEnd := min(runEnd+scanBlockSize, len(payload))
			if w.isZero(payload[runEnd:nextEnd]) != zeroRun {
				break
			}
			runEnd = nextEnd
		}

		runLength := runEnd - consumed
		if zeroRun {
			w.pendingZero += int64(runLength)
			w.logicalSize += int64(runLength)
			consumed = runEnd
			continue
		}
		if err := w.flushZeroRun(); err != nil {
			return consumed, err
		}

		written, err := w.destination.Write(payload[consumed:runEnd])
		w.logicalSize += int64(written)
		consumed += written
		if err != nil {
			return consumed, fmt.Errorf("write file data range: %w", err)
		}
		if written != runLength {
			return consumed, io.ErrShortWrite
		}
	}
	return consumed, nil
}

// Finish fixes the logical length when the byte stream ends in a hole. It does
// not synchronize or close the destination and is safe to call more than once.
func (w *Writer) Finish() error {
	if w.finished {
		return nil
	}
	if err := w.destination.Truncate(w.logicalSize); err != nil {
		return fmt.Errorf("set sparse file logical size: %w", err)
	}
	w.finished = true
	return nil
}

func (w *Writer) isZero(payload []byte) bool {
	return bytes.Equal(payload, w.zeros[:len(payload)])
}

func (w *Writer) flushZeroRun() error {
	if w.pendingZero == 0 {
		return nil
	}
	if _, err := w.destination.Seek(w.pendingZero, io.SeekCurrent); err != nil {
		return fmt.Errorf("seek over zero-filled file range: %w", err)
	}
	w.pendingZero = 0
	return nil
}
