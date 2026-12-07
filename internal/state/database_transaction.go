// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func withImmediate(ctx context.Context, db *sql.DB, fn func(*sql.Conn) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return stateUpdateError("open transaction", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			cleanup := stateUpdateError("close transaction", closeErr)
			if err == nil {
				err = cleanup
			} else {
				err = diagnostic.WithRelated(err, cleanup)
			}
		}
	}()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return stateUpdateError("begin transaction", err)
	}
	defer func() {
		if err != nil {
			if _, rollbackErr := conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`); rollbackErr != nil {
				err = diagnostic.WithRelated(err, stateUpdateError("roll back transaction", rollbackErr))
			}
		}
	}()
	if err = fn(conn); err != nil {
		return stateUpdateError("apply transaction", err)
	}
	if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "saved state update could not be committed", Fields: []diagnostic.Field{{Label: "operation", Value: "commit transaction"}, {Label: "reason", Value: normalizedDatabaseReason(err)}}, Hint: databaseRecoveryHint(err), Cause: err}
	}
	return nil
}

func withRead[T any](ctx context.Context, db *sql.DB, fn func(sqlRunner) (T, error)) (result T, err error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, stateReadError("begin transaction", err)
	}
	defer func() {
		if err == nil {
			return
		}
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = readRollbackError(err, rollbackErr)
		}
	}()
	result, err = fn(tx)
	if err != nil {
		err = stateReadError("read records", err)
		return result, err
	}
	if commitErr := tx.Commit(); commitErr != nil {
		err = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "saved state read could not be completed", Fields: []diagnostic.Field{{Label: "operation", Value: "finish read transaction"}, {Label: "reason", Value: normalizedDatabaseReason(commitErr)}}, Hint: databaseRecoveryHint(commitErr), Cause: commitErr}
		return result, err
	}
	return result, nil
}

func readRollbackError(primary, rollback error) error {
	return diagnostic.WithRelated(primary, stateReadError("roll back read transaction", rollback))
}

func stateUpdateError(operation string, cause error) error {
	if diagnostic.Primary(cause) != nil {
		return cause
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "saved state cannot be updated", Fields: []diagnostic.Field{{Label: "operation", Value: operation}, {Label: "reason", Value: normalizedDatabaseReason(cause)}}, Hint: databaseRecoveryHint(cause), Cause: cause}
}

func stateReadError(operation string, cause error) error {
	if diagnostic.Primary(cause) != nil {
		return cause
	}
	if errors.Is(cause, errInvalidStateRow) {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "saved state is invalid", Fields: []diagnostic.Field{{Label: "invalid field", Value: "database row"}}, Hint: "restore the state database from a valid backup", Cause: cause}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "saved state cannot be read", Fields: []diagnostic.Field{{Label: "operation", Value: operation}, {Label: "reason", Value: normalizedDatabaseReason(cause)}}, Hint: databaseRecoveryHint(cause), Cause: cause}
}

func databaseRecoveryHint(err error) string {
	switch normalizedDatabaseReason(err) {
	case "database is busy":
		return "wait for the other vm operation to finish and retry"
	case "filesystem is full":
		return "free space on the state filesystem and retry"
	case "filesystem is read-only":
		return "make the state filesystem writable and retry"
	default:
		return ""
	}
}

func (s *Store) write(ctx context.Context, description string, fn func(*sql.Conn) error) error {
	return s.writeWithEvents(ctx, machineEvents{}, description, fn)
}

type machineEvents struct {
	id            string
	powerChanged  bool
	readinessOnly bool
}

func (s *Store) writeWithEvents(ctx context.Context, events machineEvents, description string, fn func(*sql.Conn) error) error {
	db, err := s.database(ctx)
	if err != nil {
		return err
	}
	return action.Do(ctx, description, func() error {
		var changed []string
		err := s.withDatabaseLock(ctx, db, func(current *sql.DB) error {
			err := withImmediate(ctx, current, func(conn *sql.Conn) error {
				if err := fn(conn); err != nil || s.requestReconcile == nil {
					return err
				}
				rows, err := conn.QueryContext(ctx, "UPDATE machines SET reconcile_notify=0 WHERE reconcile_notify=1 RETURNING id")
				if err != nil {
					return err
				}
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						return errors.Join(err, rows.Close())
					}
					changed = append(changed, id)
				}
				return errors.Join(rows.Err(), rows.Close())
			})
			if err == nil && len(s.waiters) > 0 && (events.id != "" || events.powerChanged) {
				s.notifyWaiters(context.WithoutCancel(ctx), current, events)
			}
			return err
		})
		if err == nil {
			for _, id := range changed {
				s.requestReconcile(id)
			}
		}
		return err
	})
}

func readStore[T any](ctx context.Context, store *Store, fn func(sqlRunner) (T, error)) (result T, err error) {
	read := func() (T, error) {
		var current T
		db, err := store.database(ctx)
		if err != nil {
			return current, err
		}
		err = store.withDatabaseLock(ctx, db, func(currentDB *sql.DB) error {
			var readErr error
			current, readErr = withRead(ctx, currentDB, fn)
			return readErr
		})
		return current, err
	}
	return readWithCorruptionRecovery(filepath.Join(store.dir, databaseName), read, store.Close)
}

func readWithCorruptionRecovery[T any](databasePath string, read func() (T, error), reset func() error) (result T, err error) {
	result, err = read()
	if err == nil || !isSQLiteCorruption(err) {
		return result, err
	}
	if resetErr := reset(); resetErr != nil {
		return result, diagnostic.WithRelated(
			stateDatabaseCorruptionError(databasePath, "read records", err, nil), resetErr)
	}
	result, err = read()
	if err != nil && isSQLiteCorruption(err) {
		return result, stateDatabaseCorruptionError(databasePath, "read records", err, nil)
	}
	return result, err
}

func (s *Store) withDatabaseLock(ctx context.Context, expected *sql.DB, operation func(*sql.DB) error) (returnErr error) {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	db, err := s.databaseForAccess(ctx, expected)
	if err != nil {
		return err
	}
	if s.lock == nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "state database lock is unavailable", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(s.dir, lockName)}}}
	}
	lockTimeout := s.databaseLockTimeout()
	deadline := time.Now().Add(lockTimeout)
	for {
		err := syscall.Flock(int(s.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "state database is busy", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(s.dir, lockName)}, {Label: "configured timeout", Value: lockTimeout.String()}}, Hint: "wait for the other vm operation to finish and retry", Cause: err}
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return statePathError("state database lock wait was canceled", filepath.Join(s.dir, lockName), ctx.Err())
		case <-timer.C:
		}
	}
	defer func() {
		if unlockErr := syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN); unlockErr != nil {
			cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "state database lock cannot be released", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(s.dir, lockName)}}, Cause: unlockErr}
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()
	return operation(db)
}

func (s *Store) databaseForAccess(ctx context.Context, expected *sql.DB) (*sql.DB, error) {
	s.mu.Lock()
	current := s.db
	s.mu.Unlock()
	if current == expected {
		return current, nil
	}
	return s.database(ctx)
}
