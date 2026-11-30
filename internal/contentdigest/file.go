// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package contentdigest

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

var errExtentUnavailable = errors.New("filesystem does not expose data extents")

type seekFunc func(int, int64, int) (int64, error)

// File hashes an existing regular artifact. Known holes are skipped for the
// nonzero algorithm; filesystems without extent queries use the same canonical
// digest through sequential reads. Legacy SHA-256 still hashes every byte.
func File(ctx context.Context, path, algorithm string) (_ int64, _ string, returnErr error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	file, err := os.Open(path) // #nosec G304 -- caller selects the existing artifact whose content is being verified
	if err != nil {
		return 0, "", err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	return digestFile(ctx, file, algorithm, unix.Seek)
}

func digestFile(ctx context.Context, file *os.File, algorithm string, seek seekFunc) (int64, string, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, "", err
	}
	if !info.Mode().IsRegular() {
		return 0, "", fmt.Errorf("image content must be a regular file")
	}
	w, err := New(algorithm, info.Size())
	if err != nil {
		return 0, "", err
	}
	pool := new(bufferPool)
	defer pool.release()
	sequential := algorithm == SHA256
	if !sequential {
		if err := hashExtents(ctx, file, w, info.Size(), seek, pool); err != nil {
			if !errors.Is(err, errExtentUnavailable) {
				return 0, "", err
			}
			// Restart from byte zero if support disappears after earlier extents.
			w, err = New(algorithm, info.Size())
			if err != nil {
				return 0, "", err
			}
			sequential = true
		}
	}
	if sequential {
		if err := w.copyRange(ctx, file, 0, info.Size(), pool); err != nil {
			return 0, "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	after, err := file.Stat()
	if err != nil {
		return 0, "", err
	}
	if after.Size() != info.Size() {
		return 0, "", fmt.Errorf("image content size changed during verification")
	}
	digest, err := w.Sum()
	if err != nil {
		return 0, "", err
	}
	return info.Size(), digest, nil
}

func hashExtents(ctx context.Context, file *os.File, w *Writer, size int64, seek seekFunc, pool *bufferPool) error {
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := seek(int(file.Fd()), offset, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			return w.SkipZeros(size - offset)
		}
		if err != nil {
			return extentError(err)
		}
		if data < offset || data > size {
			return fmt.Errorf("filesystem returned an invalid image data extent")
		}
		if err := w.SkipZeros(data - offset); err != nil {
			return err
		}
		if data == size {
			return nil
		}
		hole, err := seek(int(file.Fd()), data, unix.SEEK_HOLE)
		if err != nil {
			return extentError(err)
		}
		if hole <= data {
			return fmt.Errorf("filesystem returned an invalid image hole extent")
		}
		hole = min(hole, size)
		if err := w.copyRange(ctx, file, data, hole-data, pool); err != nil {
			return err
		}
		offset = hole
	}
	return nil
}

func extentError(err error) error {
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) {
		return errors.Join(errExtentUnavailable, err)
	}
	return fmt.Errorf("read image data extents: %w", err)
}
