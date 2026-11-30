// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"fmt"
	"io"
)

const snapshotReadBufferSize = 4 << 20

// copySnapshotAsset overlaps regular-file reads with hashing and archive writes.
// Two reusable buffers bound memory: one consumer buffer and at most one queued
// buffer. The reader is joined before returning, including on writer failure.
// Cancellation cannot interrupt an already-running regular-file read.
func copySnapshotAsset(ctx context.Context, dst io.Writer, src io.Reader, size int, ahead bool) (int64, error) {
	if size <= 0 {
		return 0, fmt.Errorf("snapshot read buffer must be positive")
	}
	if !ahead {
		return io.CopyBuffer(dst, &contextReader{ctx: ctx, reader: src}, make([]byte, size))
	}
	ctx, cancel := context.WithCancel(ctx)
	type chunk struct {
		data []byte
		err  error
	}
	free := make(chan []byte, 2)
	free <- make([]byte, size)
	free <- make([]byte, size)
	ready := make(chan chunk, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(ready)
		empty := 0
		for {
			var buf []byte
			select {
			case <-ctx.Done():
				return
			case buf = <-free:
			}
			n, err := src.Read(buf)
			if n == 0 && err == nil {
				empty++
				if empty >= 100 {
					err = io.ErrNoProgress
				}
			} else {
				empty = 0
			}
			select {
			case <-ctx.Done():
				return
			case ready <- chunk{buf[:n], err}:
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() { cancel(); <-done }()
	var total int64
	for {
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case c, ok := <-ready:
			if !ok {
				return total, ctx.Err()
			}
			if err := ctx.Err(); err != nil {
				return total, err
			}
			if len(c.data) != 0 {
				n, err := dst.Write(c.data)
				if n < 0 || n > len(c.data) {
					return total, fmt.Errorf("invalid snapshot write count: %d", n)
				}
				total += int64(n)
				if err != nil {
					return total, err
				}
				if n != len(c.data) {
					return total, io.ErrShortWrite
				}
			}
			if c.err != nil {
				if c.err == io.EOF {
					return total, nil
				}
				return total, c.err
			}
			free <- c.data[:cap(c.data)]
		}
	}
}
