// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicefs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestSharedLockCancellationAndRelease(t *testing.T) {
	directory := t.TempDir()
	_, a := openTestFS(t, directory)
	_, b := openTestFS(t, directory)
	first, second := a.(device.LockedFileSystem), b.(device.LockedFileSystem)
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	sentinel := errors.New("callback failed")
	go func() {
		done <- first.WithLock(t.Context(), "boot.lock", func() error { close(held); <-release; return sentinel })
	}()
	<-held
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	err := second.WithLock(ctx, "boot.lock", func() error { t.Error("overlapping lock ownership"); return nil })
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("contention cancellation: %v", err)
	}
	if err := <-done; !errors.Is(err, sentinel) {
		t.Fatalf("callback error: %v", err)
	}
	entered := false
	if err := second.WithLock(t.Context(), "boot.lock", func() error { entered = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !entered {
		t.Fatal("lock was not released")
	}
}
