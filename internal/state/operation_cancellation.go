// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"path/filepath"
	"sync"

	"github.com/NVIDIA/vmctl/internal/invocation"
)

type machineOperationCancellations struct {
	graceful    map[*machineControlRegistration]context.CancelCauseFunc
	forced      int
	latestForce *machineControlRegistration
	preempted   bool
}

type machineControlRegistration struct {
	store *Store
	entry *machineOperationCancellations
	force bool
}

type machineControlContextKey struct{}

// MachineControlContext registers a graceful or forced control operation
// before it waits for its machine claim. A force request cancels graceful
// predecessors and prevents newly arriving graceful waits from getting ahead
// of it. This only coordinates daemon goroutines sharing a Store; all callers
// must still acquire the normal machine claim before performing effects.
func (s *Store) MachineControlContext(ctx context.Context, machineID string, force bool) (context.Context, func(), error) {
	key, err := machineOperationLockName(machineID)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, machineOperationClaimWaitError(machineID, filepath.Join(s.dir, key), err)
	}
	controlCtx, cancel := context.WithCancelCause(ctx)
	token := &machineControlRegistration{store: s, force: force}
	s.operationMu.Lock()
	if s.operationCancellations == nil {
		s.operationCancellations = make(map[string]*machineOperationCancellations)
	}
	entry := s.operationCancellations[key]
	if entry == nil {
		entry = &machineOperationCancellations{graceful: make(map[*machineControlRegistration]context.CancelCauseFunc)}
		s.operationCancellations[key] = entry
	}
	token.entry = entry
	controlCtx = context.WithValue(controlCtx, machineControlContextKey{}, token)
	var interrupt []context.CancelCauseFunc
	if force {
		entry.forced++
		entry.latestForce = token
		entry.preempted = entry.preempted || len(entry.graceful) != 0
		for _, predecessor := range entry.graceful {
			interrupt = append(interrupt, predecessor)
		}
	} else {
		entry.graceful[token] = cancel
		if entry.forced != 0 {
			interrupt = append(interrupt, cancel)
		}
	}
	s.operationMu.Unlock()
	for _, interruptWait := range interrupt {
		interruptWait(invocation.ErrOperationPreempted)
	}
	var once sync.Once
	return controlCtx, func() {
		once.Do(func() {
			s.operationMu.Lock()
			if force {
				entry.forced--
			} else {
				delete(entry.graceful, token)
			}
			if entry.forced == 0 && len(entry.graceful) == 0 {
				delete(s.operationCancellations, key)
			}
			s.operationMu.Unlock()
			cancel(nil)
		})
	}, nil
}

// MachineControlClaimed records that a force request acquired the normal claim
// and handled its operation. Older canceled waiters may not clean its intent.
// Callers must still hold the machine claim when calling this method.
func (s *Store) MachineControlClaimed(ctx context.Context) {
	registration, _ := ctx.Value(machineControlContextKey{}).(*machineControlRegistration)
	if registration == nil || registration.store != s || !registration.force {
		return
	}
	s.operationMu.Lock()
	registration.entry.preempted = false
	s.operationMu.Unlock()
}

// MachineControlNeedsCleanup identifies an abandoned force request that still
// owns interrupted work. A newer force inherits that work until a force request
// accepts it under the normal claim. Recheck this while holding that claim.
func (s *Store) MachineControlNeedsCleanup(ctx context.Context) bool {
	registration, _ := ctx.Value(machineControlContextKey{}).(*machineControlRegistration)
	if registration == nil || registration.store != s || !registration.force {
		return false
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	return registration.entry.preempted && registration.entry.latestForce == registration
}
