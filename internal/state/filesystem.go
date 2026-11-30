// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

// openStateDirectory walks the state path one component at a time. Holding the
// returned descriptor makes subsequent state-file operations independent of
// path replacement, while O_NOFOLLOW rejects symlinks at every component.
func openStateDirectory(path string, owner sudoOwner, restoreOwner bool) (*os.File, bool, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return nil, false, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "state directory path must be absolute", Fields: []diagnostic.Field{{Label: "received path", Value: path}}}
	}

	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, false, statePathError("state directory cannot be accessed", clean, err)
	}
	currentPath := string(filepath.Separator)
	directoryExisted := true
	components := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	for index, component := range components {
		if component == "" {
			continue
		}
		componentPath := filepath.Join(currentPath, component)
		next, openErr := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		created := false
		if errors.Is(openErr, unix.ENOENT) {
			mkdirErr := unix.Mkdirat(fd, component, 0o700)
			if mkdirErr != nil && !errors.Is(mkdirErr, unix.EEXIST) {
				primary := statePathError("state directory cannot be created", componentPath, mkdirErr)
				return nil, false, diagnostic.WithRelated(primary, unix.Close(fd))
			}
			created = mkdirErr == nil
			next, openErr = unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		if openErr != nil {
			found, exists, typeErr := statePathTypeAt(fd, component)
			var primary error
			if exists && found != "directory" {
				primary = unsafeStatePathError("state directory has an unsafe type", componentPath, "directory", found)
			} else {
				primary = statePathError("state directory cannot be accessed", componentPath, openErr)
			}
			if typeErr != nil {
				primary = diagnostic.WithRelated(primary, statePathError("state directory type cannot be inspected", componentPath, typeErr))
			}
			return nil, false, diagnostic.WithRelated(primary, unix.Close(fd))
		}
		if created && restoreOwner {
			if chownErr := unix.Fchown(next, owner.uid, owner.gid); chownErr != nil {
				primary := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "state directory ownership cannot be secured", Fields: []diagnostic.Field{{Label: "expected path", Value: componentPath}, {Label: "reason", Value: normalizedFilesystemReason(chownErr)}}, Cause: chownErr}
				return nil, false, diagnostic.WithRelated(primary, unix.Close(next), unix.Close(fd))
			}
		}
		if index == len(components)-1 && created {
			directoryExisted = false
		}
		if closeErr := unix.Close(fd); closeErr != nil {
			primary := statePathError("state directory cannot be accessed", currentPath, closeErr)
			return nil, false, diagnostic.WithRelated(primary, unix.Close(next))
		}
		fd = next
		currentPath = componentPath
	}
	return os.NewFile(uintptr(fd), clean), directoryExisted, nil
}

func openStateFile(directory *os.File, displayDir, name, summary string, flags int, mode uint32) (*os.File, error) {
	displayPath := filepath.Join(displayDir, name)
	fd, err := unix.Openat(int(directory.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, mode)
	if err != nil {
		found, exists, typeErr := statePathTypeAt(int(directory.Fd()), name)
		if typeErr != nil {
			primary := statePathError(summary, displayPath, err)
			return nil, diagnostic.WithRelated(primary, statePathError("state file type cannot be inspected", displayPath, typeErr))
		}
		if exists && found != "regular file" {
			return nil, unsafeStatePathError("state file has an unsafe type", displayPath, "regular file", found)
		}
		return nil, statePathError(summary, displayPath, err)
	}
	file := os.NewFile(uintptr(fd), displayPath)
	info, err := file.Stat()
	if err != nil {
		return nil, diagnostic.WithRelated(statePathError(summary, displayPath, err), file.Close())
	}
	if !info.Mode().IsRegular() {
		primary := unsafeStatePathError("state file has an unsafe type", displayPath, "regular file", fileType(info))
		return nil, diagnostic.WithRelated(primary, file.Close())
	}
	return file, nil
}

func openOptionalStateFile(directory *os.File, displayDir, name string) (*os.File, error) {
	file, err := openStateFile(directory, displayDir, name, "state file cannot be accessed", unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return file, err
}

func validateOptionalStateFiles(directory *os.File, displayDir string, names ...string) error {
	for _, name := range names {
		file, err := openOptionalStateFile(directory, displayDir, name)
		if err != nil {
			return err
		}
		if file != nil {
			if err := file.Close(); err != nil {
				return statePathError("state file cannot be accessed", filepath.Join(displayDir, name), err)
			}
		}
	}
	return nil
}

func statePathTypeAt(directoryFD int, name string) (string, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(directoryFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return "", false, nil
		}
		return "", false, err
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return "directory", true, nil
	case unix.S_IFREG:
		return "regular file", true, nil
	case unix.S_IFLNK:
		return "symbolic link", true, nil
	default:
		return "special file", true, nil
	}
}

func unsafeStatePathError(summary, path, expected, found string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeCorrupt, Summary: summary,
		Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "expected type", Value: expected}, {Label: "found", Value: found}},
		Hint:   "inspect the state directory before retrying",
	}
}

func stateDatabaseAccessPath(directory *os.File) string {
	return stateFileAccessPath(directory, databaseName)
}

func stateFileAccessPath(directory *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", directory.Fd(), name)
}
