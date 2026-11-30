// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/logging"
)

const machineOperationLockPrefix = "machine-operation-"

type memoryOperationClaim struct {
	token chan struct{}
	users int
}

// ClaimMachineOperation serializes external effects and their catalog updates
// for one machine. Daemon goroutines sharing a Store acquire the in-memory
// claim before touching SQLite. The file claim remains as a compatibility
// boundary for direct privileged invocations using a separate Store.
func (s *Store) ClaimMachineOperation(ctx context.Context, machineID string) (func() error, error) {
	release, acquired, err := s.claimMachineOperation(ctx, machineID, true)
	if err != nil {
		return nil, err
	}
	if !acquired {
		return nil, &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "machine operation claim is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "reason", Value: "blocking claim returned without acquisition"}},
		}
	}
	return release, nil
}

// TryClaimMachineOperation acquires one machine claim without waiting. A busy
// claim is reported as acquired=false so maintenance can skip that machine;
// user-requested operations continue to use ClaimMachineOperation and wait.
func (s *Store) TryClaimMachineOperation(ctx context.Context, machineID string) (release func() error, acquired bool, err error) {
	return s.claimMachineOperation(ctx, machineID, false)
}

func (s *Store) claimMachineOperation(ctx context.Context, machineID string, wait bool) (release func() error, acquired bool, err error) {
	lockName, err := machineOperationLockName(machineID)
	if err != nil {
		return nil, false, err
	}
	lockPath := filepath.Join(s.dir, lockName)
	releaseMemory, acquired, err := s.claimMachineOperationMemory(ctx, machineID, lockName, lockPath, wait)
	if err != nil {
		return nil, false, err
	}
	if !acquired {
		return nil, false, nil
	}
	releaseFile, acquired, err := s.claimMachineOperationFile(ctx, machineID, lockName, lockPath, wait)
	if err != nil {
		releaseMemory()
		return nil, false, err
	}
	if !acquired {
		releaseMemory()
		return nil, false, nil
	}
	var once sync.Once
	var releaseErr error
	return func() error {
		once.Do(func() {
			releaseErr = releaseFile()
			releaseMemory()
		})
		return releaseErr
	}, true, nil
}

func (s *Store) claimMachineOperationMemory(ctx context.Context, machineID, lockName, lockPath string, wait bool) (func(), bool, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, false, machineOperationClaimWaitError(machineID, lockPath, ctxErr)
	}
	s.operationMu.Lock()
	if s.operationClaims == nil {
		s.operationClaims = make(map[string]*memoryOperationClaim)
	}
	claim := s.operationClaims[lockName]
	if claim == nil {
		claim = &memoryOperationClaim{token: make(chan struct{}, 1)}
		claim.token <- struct{}{}
		s.operationClaims[lockName] = claim
	}
	claim.users++
	s.operationMu.Unlock()

	waitStarted := time.Now()
	if wait {
		logging.Debug(ctx, "machine operation memory claim waiting", "machine_id", machineID)
	}
	if wait {
		select {
		case <-ctx.Done():
			s.releaseMachineOperationMemoryReference(lockName, claim)
			return nil, false, machineOperationClaimWaitError(machineID, lockPath, ctx.Err())
		case <-claim.token:
		}
	} else {
		select {
		case <-claim.token:
		default:
			s.releaseMachineOperationMemoryReference(lockName, claim)
			return nil, false, nil
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		claim.token <- struct{}{}
		s.releaseMachineOperationMemoryReference(lockName, claim)
		return nil, false, machineOperationClaimWaitError(machineID, lockPath, ctxErr)
	}
	logging.Debug(ctx, "machine operation memory claim acquired", "machine_id", machineID, "wait_duration", time.Since(waitStarted))
	var once sync.Once
	return func() {
		once.Do(func() {
			claim.token <- struct{}{}
			s.releaseMachineOperationMemoryReference(lockName, claim)
			logging.Debug(ctx, "machine operation memory claim released", "machine_id", machineID)
		})
	}, true, nil
}

func (s *Store) releaseMachineOperationMemoryReference(lockName string, expected *memoryOperationClaim) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	claim := s.operationClaims[lockName]
	if claim != expected {
		return
	}
	claim.users--
	if claim.users == 0 {
		delete(s.operationClaims, lockName)
	}
}

func (s *Store) claimMachineOperationFile(ctx context.Context, machineID, lockName, lockPath string, wait bool) (func() error, bool, error) {
	if _, err := s.database(ctx); err != nil {
		return nil, false, err
	}

	owner, sudo, err := s.sudoOwnership()
	if err != nil {
		return nil, false, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine operation claim cannot be prepared",
			Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "reason", Value: "invoking user identity is invalid"}}, Cause: err,
		}
	}

	s.accessMu.Lock()
	if s.directory == nil {
		s.accessMu.Unlock()
		return nil, false, &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "machine operation claim is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}},
		}
	}
	lock, openErr := openStateFile(s.directory, s.dir, lockName, "machine operation lock cannot be opened", syscall.O_CREAT|syscall.O_RDWR, 0o600)
	if openErr == nil {
		openErr = lock.Chmod(0o600)
		if openErr != nil {
			openErr = &diagnostic.Error{
				Code: diagnostic.CodePermission, Summary: "machine operation lock permissions cannot be secured",
				Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}, {Label: "expected permissions", Value: "0600"}}, Cause: openErr,
			}
		}
	}
	if openErr == nil && sudo {
		if chownErr := s.stateFileChown()(lock, owner.uid, owner.gid); chownErr != nil {
			openErr = &diagnostic.Error{
				Code: diagnostic.CodePermission, Summary: "machine operation lock ownership cannot be secured",
				Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}, {Label: "reason", Value: normalizedFilesystemReason(chownErr)}}, Cause: chownErr,
			}
		}
	}
	s.accessMu.Unlock()
	if openErr != nil {
		if lock != nil {
			openErr = diagnostic.WithRelated(openErr, lock.Close())
		}
		return nil, false, openErr
	}

	waitStarted := time.Now()
	if wait {
		logging.Debug(ctx, "machine operation claim waiting", "machine_id", machineID, "lock_path", lockPath)
	}
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, diagnostic.WithRelated(machineOperationClaimWaitError(machineID, lockPath, ctxErr), lock.Close())
		}
		claimErr := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if claimErr == nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, false, diagnostic.WithRelated(machineOperationClaimWaitError(machineID, lockPath, ctxErr), releaseMachineOperationClaim(lock, machineID, lockPath))
			}
			var once sync.Once
			var releaseErr error
			logging.Debug(ctx, "machine operation claim acquired", "machine_id", machineID, "lock_path", lockPath, "wait_duration", time.Since(waitStarted))
			return func() error {
				once.Do(func() {
					releaseErr = releaseMachineOperationClaim(lock, machineID, lockPath)
					if releaseErr == nil {
						logging.Debug(ctx, "machine operation claim released", "machine_id", machineID, "lock_path", lockPath)
					}
				})
				return releaseErr
			}, true, nil
		}
		if !errors.Is(claimErr, syscall.EWOULDBLOCK) {
			failure := &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "machine operation claim cannot be acquired",
				Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}},
				Hint:   "inspect the machine operation lock and retry", Cause: claimErr,
			}
			return nil, false, diagnostic.WithRelated(failure, lock.Close())
		}
		if !wait {
			if closeErr := lock.Close(); closeErr != nil {
				return nil, false, &diagnostic.Error{
					Code: diagnostic.CodeUnavailable, Summary: "unacquired machine operation claim cannot be closed",
					Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}}, Cause: closeErr,
				}
			}
			return nil, false, nil
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, false, diagnostic.WithRelated(machineOperationClaimWaitError(machineID, lockPath, ctx.Err()), lock.Close())
		case <-timer.C:
		}
	}
}

func machineOperationLockName(machineID string) (string, error) {
	if machineID == "" || strings.TrimSpace(machineID) != machineID {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "machine operation claim is unavailable",
			Fields: []diagnostic.Field{{Label: "problem", Value: "machine ID is invalid"}},
		}
	}
	digest := sha256.Sum256([]byte(strings.ToLower(machineID)))
	return fmt.Sprintf("%s%x.lock", machineOperationLockPrefix, digest), nil
}

func machineOperationClaimWaitError(machineID, lockPath string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine operation claim wait was canceled",
		Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}},
		Hint:   "wait for the current machine operation to finish and retry", Cause: cause,
	}
}

func releaseMachineOperationClaim(lock *os.File, machineID, lockPath string) error {
	claimErr := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	closeErr := lock.Close()
	if claimErr == nil && closeErr == nil {
		return nil
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine operation claim cannot be released",
		Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: lockPath}},
		Hint:   "inspect the machine before retrying the operation", Cause: errors.Join(claimErr, closeErr),
	}
}
