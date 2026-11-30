// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
	"modernc.org/sqlite"
)

const migrationBackupTimeFormat = "20060102T150405.000000000Z"

type onlineBackuper interface {
	NewBackup(string) (*sqlite.Backup, error)
}

func createMigrationBackup(
	ctx context.Context,
	db *sql.DB,
	directory *os.File,
	stateDir string,
	sourceVersion, targetVersion int64,
	owner sudoOwner,
	restoreOwner bool,
	chown stateFileChown,
) (backupPath string, returnErr error) {
	stamp := time.Now().UTC().Format(migrationBackupTimeFormat)
	finalName := fmt.Sprintf("state.db.pre-migration-v%d-to-v%d-%s.db", sourceVersion, targetVersion, stamp)
	temporaryName := "." + finalName + ".tmp"
	temporaryPath := filepath.Join(stateDir, temporaryName)
	finalPath := filepath.Join(stateDir, finalName)

	temporary, err := openStateFile(directory, stateDir, temporaryName, "state migration backup cannot be created", unix.O_CREAT|unix.O_EXCL|unix.O_RDWR, 0o600)
	if err != nil {
		return "", migrationBackupError("create temporary backup", filepath.Join(stateDir, temporaryName), sourceVersion, targetVersion, err)
	}
	temporaryExists := true
	defer func() {
		if !temporaryExists {
			return
		}
		for _, incompleteName := range []string{temporaryName, temporaryName + "-wal", temporaryName + "-shm"} {
			if cleanupErr := unix.Unlinkat(int(directory.Fd()), incompleteName, 0); cleanupErr != nil && !errors.Is(cleanupErr, unix.ENOENT) {
				cleanup := migrationBackupError("remove incomplete backup", filepath.Join(stateDir, incompleteName), sourceVersion, targetVersion, cleanupErr)
				if returnErr == nil {
					returnErr = cleanup
				} else {
					returnErr = diagnostic.WithRelated(returnErr, cleanup)
				}
			}
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		primary := migrationBackupError("secure temporary backup permissions", temporaryPath, sourceVersion, targetVersion, err)
		return "", diagnostic.WithRelated(primary, temporary.Close())
	}
	if restoreOwner {
		if err := chown(temporary, owner.uid, owner.gid); err != nil {
			primary := migrationBackupError("restore invoking-user ownership", temporaryPath, sourceVersion, targetVersion, err)
			return "", diagnostic.WithRelated(primary, temporary.Close())
		}
	}
	if err := temporary.Close(); err != nil {
		return "", migrationBackupError("close temporary backup", temporaryPath, sourceVersion, targetVersion, err)
	}

	if err := copySQLiteDatabase(ctx, db, stateFileAccessPath(directory, temporaryName)); err != nil {
		return "", migrationBackupError("copy consistent SQLite state", temporaryPath, sourceVersion, targetVersion, err)
	}
	if err := verifyMigrationBackup(ctx, stateFileAccessPath(directory, temporaryName), sourceVersion); err != nil {
		return "", migrationBackupError("verify copied SQLite state", temporaryPath, sourceVersion, targetVersion, err)
	}
	if err := syncMigrationBackup(directory, stateDir, temporaryName, owner, restoreOwner, chown); err != nil {
		return "", migrationBackupError("make copied SQLite state durable", temporaryPath, sourceVersion, targetVersion, err)
	}
	if err := unix.Renameat2(int(directory.Fd()), temporaryName, int(directory.Fd()), finalName, unix.RENAME_NOREPLACE); err != nil {
		return "", migrationBackupError("publish migration backup", finalPath, sourceVersion, targetVersion, err)
	}
	temporaryExists = false
	if err := directory.Sync(); err != nil {
		return "", migrationBackupError("make backup publication durable", finalPath, sourceVersion, targetVersion, err)
	}
	return finalPath, nil
}

func copySQLiteDatabase(ctx context.Context, db *sql.DB, destination string) (returnErr error) {
	connection, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			if returnErr == nil {
				returnErr = closeErr
			} else {
				returnErr = errors.Join(returnErr, closeErr)
			}
		}
	}()
	if err := connection.Raw(func(raw any) error {
		backuper, ok := raw.(onlineBackuper)
		if !ok {
			return errors.New("SQLite driver does not provide the online backup API")
		}
		backup, err := backuper.NewBackup(destination)
		if err != nil {
			return err
		}
		var stepErr error
		for {
			if err := ctx.Err(); err != nil {
				stepErr = err
				break
			}
			more, err := backup.Step(256)
			if err != nil {
				stepErr = err
				break
			}
			if !more {
				break
			}
		}
		destinationConnection, finishErr := backup.Commit()
		var closeErr error
		if destinationConnection != nil {
			closeErr = destinationConnection.Close()
		}
		return errors.Join(stepErr, finishErr, closeErr)
	}); err != nil {
		return err
	}
	return normalizeMigrationBackup(ctx, destination)
}

func normalizeMigrationBackup(ctx context.Context, accessPath string) (returnErr error) {
	dsn := "file:" + filepath.ToSlash(accessPath) + "?mode=rw&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, closeErr)
		}
	}()
	var journalMode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&journalMode); err != nil {
		return err
	}
	if !strings.EqualFold(journalMode, "delete") {
		return fmt.Errorf("copied SQLite journal mode is %q instead of delete", journalMode)
	}
	return nil
}

func verifyMigrationBackup(ctx context.Context, accessPath string, expectedVersion int64) (returnErr error) {
	dsn := "file:" + filepath.ToSlash(accessPath) + "?mode=ro&_pragma=query_only(1)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			if returnErr == nil {
				returnErr = closeErr
			} else {
				returnErr = errors.Join(returnErr, closeErr)
			}
		}
	}()
	if err := db.PingContext(ctx); err != nil {
		return err
	}
	var integrity string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("SQLite integrity check reported %q", integrity)
	}
	version, err := readStoredSchemaVersion(ctx, db)
	if err != nil {
		return err
	}
	if version != expectedVersion {
		return fmt.Errorf("copied schema version is %d instead of %d", version, expectedVersion)
	}
	return nil
}

func readStoredSchemaVersion(ctx context.Context, db *sql.DB) (int64, error) {
	var gooseTable, legacyTable int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'goose_db_version'`).Scan(&gooseTable); err != nil {
		return 0, err
	}
	if gooseTable != 0 {
		var version int64
		if err := db.QueryRowContext(ctx, `SELECT coalesce(max(version_id), 0) FROM goose_db_version WHERE is_applied = 1`).Scan(&version); err != nil {
			return 0, err
		}
		return version, nil
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&legacyTable); err != nil {
		return 0, err
	}
	if legacyTable == 0 {
		return 0, errors.New("migration history is missing from copied state")
	}
	var version int64
	if err := db.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, err
	}
	return version, nil
}

func syncMigrationBackup(directory *os.File, stateDir, name string, owner sudoOwner, restoreOwner bool, chown stateFileChown) error {
	backup, err := openStateFile(directory, stateDir, name, "state migration backup cannot be accessed", unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	var operationErr error
	if err := backup.Chmod(0o600); err != nil {
		operationErr = err
	} else if restoreOwner {
		operationErr = chown(backup, owner.uid, owner.gid)
	}
	if operationErr == nil {
		operationErr = backup.Sync()
	}
	if closeErr := backup.Close(); closeErr != nil {
		operationErr = errors.Join(operationErr, closeErr)
	}
	return operationErr
}

func migrationBackupError(stage, path string, sourceVersion, targetVersion int64, cause error) error {
	code := diagnostic.CodeUnavailable
	reason := normalizedFilesystemReason(cause)
	hint := "correct the state filesystem problem and retry; migration was not started"
	if errors.Is(cause, os.ErrPermission) || errors.Is(cause, syscall.EACCES) || errors.Is(cause, syscall.EPERM) {
		code = diagnostic.CodePermission
	}
	message := strings.ToLower(cause.Error())
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		code = diagnostic.CodeTimeout
		reason = "operation timed out"
		hint = "retry the command; migration was not started"
	case errors.Is(cause, context.Canceled):
		reason = "operation was canceled"
		hint = "retry the command; migration was not started"
	case strings.Contains(message, "integrity") || strings.Contains(message, "schema version") || strings.Contains(message, "migration history"):
		code = diagnostic.CodeCorrupt
		reason = "copied database did not pass verification"
		hint = "preserve the source database and inspect its integrity before retrying; migration was not started"
	case strings.Contains(strings.ToLower(stage), "sqlite"):
		reason = normalizedDatabaseReason(cause)
	}
	return &diagnostic.Error{
		Code: code, Summary: "state database migration backup failed",
		Fields: []diagnostic.Field{
			{Label: "backup path", Value: path},
			{Label: "source schema version", Value: strconv.FormatInt(sourceVersion, 10)},
			{Label: "target schema version", Value: strconv.FormatInt(targetVersion, 10)},
			{Label: "stage", Value: stage},
			{Label: "reason", Value: reason},
		},
		Hint:  hint,
		Cause: cause,
	}
}
