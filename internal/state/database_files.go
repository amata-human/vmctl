// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	sqlite3 "modernc.org/sqlite/lib"
)

func statePathError(summary, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	hint := "verify ownership and permissions for the state directory"
	if strings.Contains(summary, "directory") {
		hint = "choose a writable directory or correct its ownership and permissions"
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "reason", Value: normalizedFilesystemReason(cause)}}, Hint: hint, Cause: cause}
}

func normalizedFilesystemReason(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, syscall.ENOSPC):
		return "filesystem is full"
	case errors.Is(err, syscall.EROFS):
		return "filesystem is read-only"
	default:
		return "filesystem error"
	}
}

func normalizedDatabaseReason(err error) string {
	type sqliteErrorCoder interface {
		Code() int
	}
	var sqliteError sqliteErrorCoder
	if errors.As(err, &sqliteError) && sqliteError.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
		return "foreign key constraint failed"
	}
	message := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, syscall.ENOSPC):
		return "filesystem is full"
	case errors.Is(err, syscall.EROFS):
		return "filesystem is read-only"
	case strings.Contains(message, "busy") || strings.Contains(message, "locked"):
		return "database is busy"
	case strings.Contains(message, "not a database") || strings.Contains(message, "malformed") || strings.Contains(message, "corrupt"):
		return "database is corrupt"
	default:
		return "database is unavailable"
	}
}

func fileType(info os.FileInfo) string {
	switch {
	case info.IsDir():
		return "directory"
	case info.Mode().IsRegular():
		return "regular file"
	case info.Mode()&os.ModeSymlink != 0:
		return "symbolic link"
	default:
		return "special file"
	}
}

func invokingSudoOwner() (sudoOwner, bool, error) {
	return parseSudoOwner(os.Geteuid(), os.Getenv("SUDO_UID"), os.Getenv("SUDO_GID"))
}

func parseSudoOwner(effectiveUID int, rawUID, rawGID string) (sudoOwner, bool, error) {
	if effectiveUID != 0 {
		return sudoOwner{}, false, nil
	}
	if rawUID == "" && rawGID == "" {
		return sudoOwner{}, false, nil
	}
	uid, uidErr := strconv.Atoi(rawUID)
	gid, gidErr := strconv.Atoi(rawGID)
	if uidErr != nil || gidErr != nil || uid <= 0 || gid < 0 {
		cause := errors.Join(uidErr, gidErr)
		if cause == nil {
			cause = errors.New("sudo identity values are out of range")
		}
		return sudoOwner{}, false, fmt.Errorf("parse SUDO_UID %q and SUDO_GID %q: %w", rawUID, rawGID, cause)
	}
	return sudoOwner{uid: uid, gid: gid}, true, nil
}

type stateFileChown func(*os.File, int, int) error

func chownStateFile(file *os.File, uid, gid int) error {
	return file.Chown(uid, gid)
}

func (s *Store) sudoOwnership() (sudoOwner, bool, error) {
	if s.resolveSudoOwner != nil {
		return s.resolveSudoOwner()
	}
	return invokingSudoOwner()
}

func (s *Store) stateFileChown() stateFileChown {
	if s.chownFile != nil {
		return s.chownFile
	}
	return chownStateFile
}

func restoreStateOwnership(directory *os.File, stateDir string, owner sudoOwner, restore bool, chown stateFileChown) error {
	if !restore || stateDir == "" || directory == nil {
		return nil
	}
	var failures []error
	for _, name := range []string{lockName, databaseName, databaseName + "-wal", databaseName + "-shm"} {
		path := filepath.Join(stateDir, name)
		file, err := openOptionalStateFile(directory, stateDir, name)
		if file == nil && err == nil {
			continue
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if err := chown(file, owner.uid, owner.gid); err != nil {
			primary := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "state database cleanup failed", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "stage", Value: "restore invoking-user ownership"}, {Label: "reason", Value: normalizedFilesystemReason(err)}}, Cause: err}
			failures = append(failures, diagnostic.WithRelated(primary, file.Close()))
			continue
		}
		if err := file.Close(); err != nil {
			failures = append(failures, statePathError("state file cannot be accessed", path, err))
		}
	}
	return combineStateCleanupErrors(failures)
}

func stateDatabaseCleanupError(stage, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: "state database cleanup failed", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "stage", Value: stage}, {Label: "reason", Value: normalizedDatabaseReason(cause)}}, Cause: cause}
}

func stateFilesystemCleanupError(stage, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: "state database cleanup failed", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "stage", Value: stage}, {Label: "reason", Value: normalizedFilesystemReason(cause)}}, Cause: cause}
}

func combineStateCleanupErrors(cleanup []error) error {
	if len(cleanup) == 0 {
		return nil
	}
	return diagnostic.WithRelated(cleanup[0], cleanup[1:]...)
}
