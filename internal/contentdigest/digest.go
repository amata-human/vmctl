// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package contentdigest implements versioned disk-content digests independently
// of filesystem allocation and the surrounding image metadata identity.
package contentdigest

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"strings"
)

const (
	SHA256    = "sha256"
	Nonzero   = "sha256-nz64k-v1"
	BlockSize = 64 << 10
	domain    = "vm.image.content/sha256-nz64k/v1\x00"
)

var zeroBlock [BlockSize]byte

// Algorithm validates a digest's algorithm label and 32-byte hexadecimal value.
func Algorithm(digest string) (string, error) {
	algorithm, encoded, found := strings.Cut(digest, ":")
	if !found || (algorithm != SHA256 && algorithm != Nonzero) {
		return "", fmt.Errorf("unsupported image content digest algorithm")
	}
	if len(encoded) != sha256.Size*2 {
		return "", fmt.Errorf("image content digest must contain 32 hexadecimal bytes")
	}
	if _, err := hex.DecodeString(encoded); err != nil {
		return "", fmt.Errorf("image content digest is not hexadecimal: %w", err)
	}
	return algorithm, nil
}

// Writer hashes exactly size logical bytes. Its nonzero-block representation
// binds the total size, block size, and ordered block positions as well as data.
// Use one writer per stream; it is not safe for concurrent writes.
type Writer struct {
	algorithm                 string
	size, written, blockIndex int64
	hash                      hash.Hash
	block                     [BlockSize]byte
	record                    [8 + sha256.Size]byte
	buffered                  int
	finished                  bool
	digest                    string
}

func New(algorithm string, size int64) (*Writer, error) {
	if size < 0 {
		return nil, fmt.Errorf("image content size must not be negative")
	}
	if algorithm != SHA256 && algorithm != Nonzero {
		return nil, fmt.Errorf("unsupported image content digest algorithm")
	}
	w := &Writer{algorithm: algorithm, size: size, hash: sha256.New()}
	if algorithm == Nonzero {
		if _, err := io.WriteString(w.hash, domain); err != nil {
			return nil, err
		}
		var header [16]byte
		binary.BigEndian.PutUint64(header[:8], uint64(size))
		binary.BigEndian.PutUint64(header[8:], BlockSize)
		if _, err := w.hash.Write(header[:]); err != nil {
			return nil, err
		}
	}
	return w, nil
}

func (w *Writer) Write(payload []byte) (int, error) {
	if w.finished {
		return 0, fmt.Errorf("image content digest is already finalized")
	}
	if int64(len(payload)) > w.size-w.written {
		return 0, fmt.Errorf("image content exceeds its declared size of %d bytes", w.size)
	}
	if w.algorithm == SHA256 {
		n, err := w.hash.Write(payload)
		w.written += int64(n)
		return n, err
	}
	total := 0
	for len(payload) > 0 {
		n := copy(w.block[w.buffered:], payload)
		w.buffered += n
		w.written += int64(n)
		total += n
		payload = payload[n:]
		if w.buffered == BlockSize {
			if err := w.finishBlock(); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

// SkipZeros advances the nonzero digest through a known logical hole. It never
// incorporates host extent boundaries into the digest and handles partial blocks.
func (w *Writer) SkipZeros(count int64) error {
	if w.algorithm != Nonzero {
		return fmt.Errorf("zero skipping requires the nonzero-block content digest")
	}
	if w.finished {
		return fmt.Errorf("image content digest is already finalized")
	}
	if count < 0 || count > w.size-w.written {
		return fmt.Errorf("zero range is outside the declared image content size")
	}
	if w.buffered > 0 {
		n := int(min(count, int64(BlockSize-w.buffered)))
		clear(w.block[w.buffered : w.buffered+n])
		w.buffered += n
		w.written += int64(n)
		count -= int64(n)
		if w.buffered == BlockSize {
			if err := w.finishBlock(); err != nil {
				return err
			}
		}
	}
	whole := count / BlockSize
	w.blockIndex += whole
	w.written += whole * BlockSize
	count %= BlockSize
	if count > 0 {
		w.buffered = int(count)
		clear(w.block[:w.buffered])
		w.written += count
	}
	return nil
}

func (w *Writer) finishBlock() error {
	if !bytes.Equal(w.block[:w.buffered], zeroBlock[:w.buffered]) {
		binary.BigEndian.PutUint64(w.record[:8], uint64(w.blockIndex)) // #nosec G115 -- blockIndex starts at zero and is bounded by the nonnegative declared file length / BlockSize.
		digest := sha256.Sum256(w.block[:w.buffered])
		copy(w.record[8:], digest[:])
		if _, err := w.hash.Write(w.record[:]); err != nil {
			return err
		}
	}
	w.blockIndex++
	w.buffered = 0
	return nil
}

// Sum finalizes a complete stream and is idempotent. A truncated stream is an
// error, including when its missing suffix would have consisted entirely of zeros.
func (w *Writer) Sum() (string, error) {
	if w.written != w.size {
		return "", fmt.Errorf("image content is %d bytes; expected %d", w.written, w.size)
	}
	if !w.finished {
		if w.buffered > 0 {
			if err := w.finishBlock(); err != nil {
				return "", err
			}
		}
		w.digest = w.algorithm + ":" + hex.EncodeToString(w.hash.Sum(nil))
		w.finished = true
	}
	return w.digest, nil
}

func Bytes(algorithm string, payload []byte) (string, error) {
	w, err := New(algorithm, int64(len(payload)))
	if err != nil {
		return "", err
	}
	if _, err := w.Write(payload); err != nil {
		return "", err
	}
	return w.Sum()
}
