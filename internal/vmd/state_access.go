// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"math"
	"sync"

	"golang.org/x/sync/semaphore"
)

// stateAccess keeps removal exclusive with command and BMC state access.
// Waiting requests remain cancellable, including while a removal is queued.
type stateAccess struct {
	once sync.Once
	gate *semaphore.Weighted
}

func (s *stateAccess) semaphore() *semaphore.Weighted {
	s.once.Do(func() { s.gate = semaphore.NewWeighted(math.MaxInt64) })
	return s.gate
}

func (s *stateAccess) Lock(ctx context.Context) error {
	return s.semaphore().Acquire(ctx, math.MaxInt64)
}

func (s *stateAccess) Unlock() { s.semaphore().Release(math.MaxInt64) }

func (s *stateAccess) RLock(ctx context.Context) error {
	return s.semaphore().Acquire(ctx, 1)
}

func (s *stateAccess) RUnlock() { s.semaphore().Release(1) }
