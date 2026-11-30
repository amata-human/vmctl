// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package contextio provides streaming helpers that observe cancellation
// between reads and writes.
package contextio

import (
	"context"
	"io"
)

// Copy behaves like io.Copy but stops with the context cause once cancellation
// is observable between source reads or destination writes.
func Copy(ctx context.Context, destination io.Writer, source io.Reader) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return io.Copy(contextWriter{ctx: ctx, destination: destination}, contextReader{ctx: ctx, source: source})
}

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (r contextReader) Read(payload []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	count, err := r.source.Read(payload)
	if err == nil {
		if contextErr := r.ctx.Err(); contextErr != nil {
			return count, contextErr
		}
	}
	return count, err
}

type contextWriter struct {
	ctx         context.Context
	destination io.Writer
}

func (w contextWriter) Write(payload []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	count, err := w.destination.Write(payload)
	if err == nil {
		if contextErr := w.ctx.Err(); contextErr != nil {
			return count, contextErr
		}
	}
	return count, err
}
