// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicefs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

func (v view) WithLock(ctx context.Context, name string, action func() error) (result error) {
	if action == nil {
		return failure("lock", name, fs.ErrInvalid)
	}
	opened, err := v.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, opened.Close()) }()
	f := opened.(*file)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return failure("lock", name, err)
		}
		v.owner.mu.Lock()
		if f.value == nil {
			err = fs.ErrClosed
		} else {
			err = syscall.Flock(int(f.value.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		}
		v.owner.mu.Unlock()
		if err == nil {
			return action()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return failure("lock", name, err)
		}
		// Contention is an expected acquisition state, not a failed operation.
		select {
		case <-ctx.Done():
			return failure("lock", name, ctx.Err())
		case <-ticker.C:
		}
	}
}
