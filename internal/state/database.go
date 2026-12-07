// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	_ "modernc.org/sqlite"
)

const (
	databaseName = "state.db"
	lockName     = "state.lock"
)

type Store struct {
	dir              string
	requestReconcile func(string)
	waiters          map[*machineWait]struct{} // protected by accessMu

	mu        sync.Mutex
	accessMu  sync.Mutex
	db        *sql.DB
	directory *os.File
	lock      *os.File
	config    vmdconfig.VMDConfig

	resolveSudoOwner       func() (sudoOwner, bool, error)
	chownFile              stateFileChown
	backupMigration        schemaMigrationBackup
	shutdownWaits          map[string]map[*shutdownWait]struct{}
	operationMu            sync.Mutex
	operationClaims        map[string]*memoryOperationClaim
	operationCancellations map[string]*machineOperationCancellations
}

type schemaMigrationBackup func(sourceVersion, targetVersion int64) (string, error)

type sudoOwner struct {
	uid int
	gid int
}

func New(dir string, configs ...vmdconfig.VMDConfig) (*Store, error) {
	store, err := newStore(dir, filepath.Abs)
	if err != nil {
		return nil, err
	}
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		if err := configs[0].Validate(); err != nil {
			return nil, err
		}
		store.config = configs[0]
	}
	return store, nil
}

func newStore(dir string, absolutePath func(string) (string, error)) (*Store, error) {
	if dir != "" {
		absolute, err := absolutePath(dir)
		if err != nil {
			return nil, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "state directory path cannot be resolved",
				Fields: []diagnostic.Field{{Label: "received path", Value: dir}}, Cause: err,
			}
		}
		dir = absolute
	}
	return &Store{dir: dir, config: vmdconfig.Default()}, nil
}

// MustNew handles construction failure by panicking. It is intended for test
// setup where a path-resolution failure makes the test environment unusable.
func MustNew(dir string, configs ...vmdconfig.VMDConfig) *Store {
	store, err := New(dir, configs...)
	if err != nil {
		panic(err)
	}
	return store
}

func (s *Store) Dir() string { return s.dir }

// StrictHostKeyChecking reports whether the request's configuration requires
// guest SSH to verify host keys against the managed known_hosts file.
func (s *Store) StrictHostKeyChecking() bool { return s.config.StrictHostKeyChecking }

func (s *Store) databaseLockTimeout() time.Duration {
	timeout := s.config.DatabaseLockTimeout
	if timeout <= 0 {
		timeout = vmdconfig.Default().DatabaseLockTimeout
	}
	return timeout
}

func (s *Store) Close() error {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	var cleanup []error
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			cleanup = append(cleanup, stateDatabaseCleanupError("close database", filepath.Join(s.dir, databaseName), err))
		}
		s.db = nil
	}
	if s.directory != nil {
		owner, sudo, ownerErr := s.sudoOwnership()
		if ownerErr != nil {
			cleanup = append(cleanup, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "invoking user identity is invalid", Fields: []diagnostic.Field{{Label: "source", Value: "SUDO_UID and SUDO_GID"}}, Cause: ownerErr})
		} else if ownershipErr := restoreStateOwnership(s.directory, s.dir, owner, sudo, s.stateFileChown()); ownershipErr != nil {
			cleanup = append(cleanup, ownershipErr)
		}
	}
	if s.directory != nil {
		if err := s.directory.Close(); err != nil {
			cleanup = append(cleanup, stateFilesystemCleanupError("close state directory", s.dir, err))
		}
		s.directory = nil
	}
	if s.lock != nil {
		if err := s.lock.Close(); err != nil {
			cleanup = append(cleanup, stateFilesystemCleanupError("close state lock", filepath.Join(s.dir, lockName), err))
		}
		s.lock = nil
	}
	return combineStateCleanupErrors(cleanup)
}

func DefaultDir() (string, error) {
	if dir := os.Getenv("VM_STATE_DIR"); dir != "" {
		return dir, nil
	}
	owner, ok, err := invokingSudoOwner()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "default state directory cannot be determined", Fields: []diagnostic.Field{{Label: "reason", Value: "invoking user identity is invalid"}}, Hint: "specify a directory with '--state-dir <path>'", Cause: err}
	}
	if ok {
		invokingUser, err := user.LookupId(strconv.Itoa(owner.uid))
		if err != nil {
			return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "default state directory cannot be determined", Fields: []diagnostic.Field{{Label: "reason", Value: "invoking user could not be identified"}}, Hint: "specify a directory with '--state-dir <path>'", Cause: err}
		}
		if invokingUser.HomeDir == "" {
			return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "default state directory cannot be determined", Fields: []diagnostic.Field{{Label: "reason", Value: "invoking user has no home directory"}}, Hint: "specify a directory with '--state-dir <path>'"}
		}
		return filepath.Join(invokingUser.HomeDir, ".config", "vm"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "default state directory cannot be determined", Fields: []diagnostic.Field{{Label: "reason", Value: "user configuration directory is unavailable"}}, Hint: "specify a directory with '--state-dir <path>'", Cause: err}
	}
	return filepath.Join(base, "vm"), nil
}

func (s *Store) database(ctx context.Context) (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db, nil
	}
	db, err := s.initialize(ctx)
	if err != nil {
		return nil, err
	}
	s.db = db
	return db, nil
}

func (s *Store) initialize(ctx context.Context) (database *sql.DB, returnErr error) {
	if s.dir == "" {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "state directory path is required", Fields: []diagnostic.Field{{Label: "option", Value: "--state-dir"}, {Label: "expected", Value: "a non-empty path"}}}
	}
	owner, sudo, err := s.sudoOwnership()
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "invoking user identity is invalid", Fields: []diagnostic.Field{{Label: "source", Value: "SUDO_UID and SUDO_GID"}}, Cause: err}
	}
	directory, _, err := openStateDirectory(s.dir, owner, sudo)
	if err != nil {
		return nil, err
	}
	keepDirectory := false
	var lock, databaseFile *os.File
	keepLock := false
	locked := false
	ownershipRestored := !sudo
	defer func() {
		var cleanupErrors []error
		if !ownershipRestored {
			cleanupErrors = append(cleanupErrors, restoreStateOwnership(directory, s.dir, owner, true, s.stateFileChown()))
		}
		if databaseFile != nil {
			cleanupErrors = append(cleanupErrors, databaseFile.Close())
		}
		if locked {
			cleanupErrors = append(cleanupErrors, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
		}
		if lock != nil && !keepLock {
			cleanupErrors = append(cleanupErrors, lock.Close())
		}
		if !keepDirectory {
			cleanupErrors = append(cleanupErrors, directory.Close())
		}
		cleanupErr := errors.Join(cleanupErrors...)
		if cleanupErr == nil {
			return
		}
		cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "state database initialization cleanup failed", Fields: []diagnostic.Field{{Label: "expected path", Value: s.dir}, {Label: "stage", Value: "close initialization files or release the state lock"}}, Cause: cleanupErr}
		if returnErr != nil {
			returnErr = diagnostic.WithRelated(returnErr, cleanup)
			return
		}
		if database != nil {
			cleanup = diagnostic.WithRelated(cleanup, database.Close()).(*diagnostic.Error)
			database = nil
		}
		if keepDirectory {
			cleanup = diagnostic.WithRelated(cleanup, directory.Close()).(*diagnostic.Error)
			keepDirectory = false
			s.directory = nil
		}
		if keepLock {
			cleanup = diagnostic.WithRelated(cleanup, lock.Close()).(*diagnostic.Error)
			keepLock = false
			s.lock = nil
		}
		returnErr = cleanup
	}()
	if sudo {
		info, err := directory.Stat()
		if err != nil {
			return nil, statePathError("state directory cannot be accessed", s.dir, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) != owner.uid {
			return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "state directory is not owned by the invoking user", Fields: []diagnostic.Field{{Label: "expected path", Value: s.dir}, {Label: "expected owner", Value: strconv.Itoa(owner.uid)}, {Label: "observed owner", Value: strconv.FormatUint(uint64(stat.Uid), 10)}}, Hint: "correct the directory ownership before running vm with sudo"}
		}
	}
	lock, err = openStateFile(directory, s.dir, lockName, "state lock cannot be opened", syscall.O_CREAT|syscall.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lock.Chmod(0o600); err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "state lock permissions cannot be secured", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(s.dir, lockName)}, {Label: "expected permissions", Value: "0600"}, {Label: "reason", Value: normalizedFilesystemReason(err)}}, Cause: err}
	}
	lockTimeout := s.databaseLockTimeout()
	lockDeadline := time.Now().Add(lockTimeout)
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			locked = true
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(lockDeadline) {
			return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "state database is busy", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(s.dir, lockName)}, {Label: "configured timeout", Value: lockTimeout.String()}}, Hint: "wait for the other vm operation to finish and retry", Cause: err}
		}
		select {
		case <-ctx.Done():
			return nil, statePathError("state database lock wait was canceled", filepath.Join(s.dir, lockName), ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	if err := validateOptionalStateFiles(directory, s.dir, databaseName+"-journal", databaseName+"-wal", databaseName+"-shm"); err != nil {
		return nil, err
	}
	databasePath := filepath.Join(s.dir, databaseName)
	databaseFile, err = openStateFile(directory, s.dir, databaseName, "state database cannot be opened", syscall.O_CREAT|syscall.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := databaseFile.Chmod(0o600); err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "state database permissions cannot be secured", Fields: []diagnostic.Field{{Label: "expected path", Value: databasePath}, {Label: "expected permissions", Value: "0600"}, {Label: "reason", Value: normalizedFilesystemReason(err)}}, Cause: err}
	}
	databaseInfo, err := databaseFile.Stat()
	if err != nil {
		return nil, statePathError("state database cannot be accessed", databasePath, err)
	}

	db, err := openDatabaseAt(ctx, stateDatabaseAccessPath(directory), databasePath, databaseInfo.Size() != 0)
	if err != nil {
		return nil, err
	}
	backupMigration := s.backupMigration
	if backupMigration == nil {
		backupMigration = func(sourceVersion, targetVersion int64) (string, error) {
			return createMigrationBackup(ctx, db, directory, s.dir, sourceVersion, targetVersion, owner, sudo, s.stateFileChown())
		}
	}
	if err := initializeSchemaAt(ctx, db, databasePath, backupMigration); err != nil {
		closeErr := db.Close()
		if diagnostic.Primary(err) != nil {
			return nil, diagnostic.WithRelated(err, closeErr)
		}
		primary := &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "state database migration failed", Fields: []diagnostic.Field{{Label: "source", Value: databasePath}}, Hint: "preserve the database and retry with a compatible vm version", Cause: err}
		return nil, diagnostic.WithRelated(primary, closeErr)
	}
	if err := validateOptionalStateFiles(directory, s.dir, databaseName, databaseName+"-journal", databaseName+"-wal", databaseName+"-shm"); err != nil {
		return nil, diagnostic.WithRelated(err, db.Close())
	}
	if err := restoreStateOwnership(directory, s.dir, owner, sudo, s.stateFileChown()); err != nil {
		return nil, diagnostic.WithRelated(err, db.Close())
	}
	ownershipRestored = true
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		return nil, diagnostic.WithRelated(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "state database lock cannot be released after initialization", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(s.dir, lockName)}}, Cause: err}, db.Close())
	}
	locked = false
	s.directory = directory
	s.lock = lock
	keepDirectory = true
	keepLock = true
	database = db
	return database, nil
}
