// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package firmware

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

// Prepared owns verified private bytes for a later staging commit. It must be
// closed after use. The file is unlinked immediately so process exit also cleans
// up interrupted uploads. No device storage or transaction lock is involved.
type Prepared struct {
	mu       sync.Mutex
	file     *os.File
	manifest Manifest
}

// Prepare receives a bounded package and validates all declared hashes before
// a caller acquires lifecycle or flash locks. A blocking reader must implement
// its own deadline or cancellation (the broker's connection does so).
func Prepare(ctx context.Context, m Manifest, payload io.Reader) (_ *Prepared, result error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, invalid("stage requires a payload")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.Components = append([]Component(nil), m.Components...)
	f, err := os.CreateTemp("", "vmctl-firmware-*")
	if err != nil {
		return nil, failure("upload buffer cannot be created", err)
	}
	if err := os.Remove(f.Name()); err != nil {
		return nil, failure("upload buffer cannot be unlinked", errors.Join(err, f.Close(), os.Remove(f.Name())))
	}
	defer func() {
		if result != nil {
			result = errors.Join(result, f.Close())
		}
	}()
	if _, err := io.CopyN(f, &contextReader{ctx: ctx, reader: payload}, m.Size); err != nil {
		return nil, failure("incoming payload is truncated or interrupted", err)
	}
	if err := verifyReader(contextReaderAt{ctx: ctx, reader: f}, &m); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Prepared{file: f, manifest: m}, nil
}

// Close releases the private upload buffer; repeated calls are harmless.
func (p *Prepared) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file == nil {
		return nil
	}
	err := p.file.Close()
	p.file = nil
	if err != nil {
		return failure("upload buffer cannot be closed", err)
	}
	return nil
}

// StagePrepared publishes verified bytes using bounded local I/O only. The
// caller still owns target authorization and lifecycle synchronization. PSID is
// checked again against this store; closing the buffer waits for the commit.
func (s Store) StagePrepared(ctx context.Context, p *Prepared) (Snapshot, error) {
	if p == nil {
		return Snapshot{}, invalid("stage requires a prepared upload")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file == nil {
		return Snapshot{}, invalid("prepared upload is closed")
	}
	m := p.manifest
	m.Components = append([]Component(nil), m.Components...)
	return s.stage(ctx, m, io.NewSectionReader(p.file, 0, m.Size), true)
}

type contextReaderAt struct {
	ctx    context.Context
	reader io.ReaderAt
}

func (r contextReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.ReadAt(p, off)
}
