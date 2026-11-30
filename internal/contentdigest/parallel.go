// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package contentdigest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"runtime"

	"github.com/NVIDIA/vmctl/internal/contextio"
)

const (
	// batchBlocks is the number of blocks one worker hashes per read.
	batchBlocks = 64
	// maxHashWorkers bounds hashing CPU so background verification does not
	// starve running machines.
	maxHashWorkers = 8
)

// bufferPool holds the batches of one validation. hashBlocks runs once per data
// extent, so reusing them avoids allocating (workers+2) 4 MiB buffers for every
// extent of a many-extent image. The pool is not safe for concurrent use; the
// validation that created it must release it when finished.
type bufferPool struct {
	batches []*batch
}

// take returns n quiescent batches, allocating only those not yet in the pool.
func (p *bufferPool) take(n int) []*batch {
	for len(p.batches) < n {
		p.batches = append(p.batches, &batch{buf: make([]byte, batchBlocks*BlockSize)})
	}
	return p.batches[:n]
}

// release drops every batch so their memory can be reclaimed.
func (p *bufferPool) release() {
	p.batches = nil
}

type blockSum struct {
	zero bool
	sum  [sha256.Size]byte
}

// batch is one read of up to batchBlocks whole blocks. A worker fills sums
// while the reader moves on; the consumer folds finished batches in order.
type batch struct {
	buf   []byte
	count int
	sums  [batchBlocks]blockSum
	err   error
	done  chan struct{}
}

// run reads the batch at offset and hashes its blocks. Each worker reads its
// own batch so page-cache copies scale with the hashing.
func (b *batch) run(src io.ReaderAt, offset int64) {
	defer close(b.done)
	if _, err := src.ReadAt(b.buf[:b.count*BlockSize], offset); err != nil {
		b.err = err
		return
	}
	for i := range b.count {
		block := b.buf[i*BlockSize : (i+1)*BlockSize]
		if bytes.Equal(block, zeroBlock[:]) {
			b.sums[i] = blockSum{zero: true}
			continue
		}
		b.sums[i] = blockSum{sum: sha256.Sum256(block)}
	}
}

// copyRange writes exactly n bytes of src starting at offset into w. For the nonzero digest the
// per-block hashes are computed concurrently; only the outer hash, which binds
// block order, consumes them serially, so the result equals sequential Writes.
func (w *Writer) copyRange(ctx context.Context, src io.ReaderAt, offset, n int64, pool *bufferPool) error {
	workers := min(runtime.GOMAXPROCS(0), maxHashWorkers)
	var head int64
	if w.buffered > 0 {
		head = min(n, int64(BlockSize-w.buffered))
	}
	blocks := (n - head) / BlockSize
	if w.algorithm != Nonzero || workers < 2 || blocks < 2*batchBlocks {
		return copyContext(ctx, w, io.NewSectionReader(src, offset, n))
	}
	if head > 0 {
		if err := copyContext(ctx, w, io.NewSectionReader(src, offset, head)); err != nil {
			return err
		}
	}
	if err := w.hashBlocks(ctx, src, offset+head, blocks, workers, pool); err != nil {
		return err
	}
	if tail := n - head - blocks*BlockSize; tail > 0 {
		return copyContext(ctx, w, io.NewSectionReader(src, offset+head+blocks*BlockSize, tail))
	}
	return nil
}

func copyContext(ctx context.Context, w *Writer, src io.Reader) error {
	_, err := contextio.Copy(ctx, w, src)
	return err
}

// hashBlocks consumes exactly blocks whole blocks of src starting at offset.
// The writer must be at a block boundary.
func (w *Writer) hashBlocks(ctx context.Context, src io.ReaderAt, offset, blocks int64, workers int, pool *bufferPool) error {
	if w.finished {
		return fmt.Errorf("image content digest is already finalized")
	}
	if w.buffered != 0 {
		return fmt.Errorf("parallel block hashing requires a block boundary")
	}
	if blocks*BlockSize > w.size-w.written {
		return fmt.Errorf("image content exceeds its declared size of %d bytes", w.size)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	free := make(chan *batch, workers+2)
	for _, b := range pool.take(cap(free)) {
		free <- b
	}
	// The extra buffers let the reader run ahead of the consumer but must not
	// add workers, so running batches are bounded separately.
	running := make(chan struct{}, workers)
	// ordered never blocks: at most cap(free) batches exist.
	ordered := make(chan *batch, cap(free))
	go func() {
		defer close(ordered)
		for remaining := blocks; remaining > 0; {
			var b *batch
			select {
			case b = <-free:
			case <-ctx.Done():
				return
			}
			select {
			case running <- struct{}{}:
			case <-ctx.Done():
				free <- b
				return
			}
			count := min(remaining, batchBlocks)
			b.count, b.err, b.done = int(count), nil, make(chan struct{})
			go func(offset int64) {
				defer func() { <-running }()
				b.run(src, offset)
			}(offset)
			ordered <- b
			offset += count * BlockSize
			remaining -= count
		}
	}()

	var folded int64
	var err error
	for b := range ordered {
		<-b.done
		if err == nil {
			err = b.err
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = w.foldBatch(b)
			folded += int64(b.count)
		}
		if err != nil {
			cancel()
		}
		free <- b
	}
	if err != nil {
		return err
	}
	if folded != blocks {
		return ctx.Err()
	}
	return nil
}

func (w *Writer) foldBatch(b *batch) error {
	for i := range b.count {
		if !b.sums[i].zero {
			binary.BigEndian.PutUint64(w.record[:8], uint64(w.blockIndex)) // #nosec G115 -- blockIndex starts at zero and is bounded by the nonnegative declared file length / BlockSize.
			copy(w.record[8:], b.sums[i].sum[:])
			if _, err := w.hash.Write(w.record[:]); err != nil {
				return err
			}
		}
		w.blockIndex++
		w.written += BlockSize
	}
	return nil
}
