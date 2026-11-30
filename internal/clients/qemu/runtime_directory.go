// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const runtimeDirectoryMode = 0o700

func (c *Live) machineRuntimeRootPath(machineID string) (string, error) {
	if c.RuntimeDir == "" {
		return "", runtimeValidationError("$XDG_RUNTIME_DIR/vm", "XDG_RUNTIME_DIR is not set", ErrUnsafeRuntimeDirectory)
	}
	runtimePath := filepath.Clean(c.RuntimeDir)
	if !filepath.IsAbs(runtimePath) {
		return "", runtimeValidationError(runtimePath, "runtime directory path is not absolute", ErrUnsafeRuntimeDirectory)
	}
	if !singlePathComponent(machineID) {
		return "", runtimeValidationError(filepath.Join(runtimePath, machineID), "machine ID is not a single path component", ErrUnsafeRuntimeDirectory)
	}
	return filepath.Join(runtimePath, machineID), nil
}

func (c *Live) machineRuntimePath(machineID, generation string) (string, error) {
	machinePath, err := c.machineRuntimeRootPath(machineID)
	if err != nil {
		return "", err
	}
	if generation == "" || generation == "legacy" {
		return machinePath, nil
	}
	if !singlePathComponent(generation) {
		return "", runtimeValidationError(filepath.Join(machinePath, generation), "runtime generation is not a single path component", ErrUnsafeRuntimeDirectory)
	}
	return filepath.Join(machinePath, generation), nil
}

func (c *Live) plannedMachineRuntimePath(machineID, generation string) (string, error) {
	machinePath, err := c.machineRuntimePath(machineID, generation)
	if err != nil {
		return "", err
	}
	machineRootPath, err := c.machineRuntimeRootPath(machineID)
	if err != nil {
		return "", err
	}
	runtimePath := filepath.Dir(machineRootPath)
	parentPath := filepath.Dir(runtimePath)
	parent, err := openRuntimeDirectoryPath(parentPath)
	if err != nil {
		return "", err
	}
	if err := validateOwnerOnlyRuntimeDirectory(parent, parentPath); err != nil {
		return "", errors.Join(err, closePlannedRuntimeDirectory(parent, parentPath))
	}
	runtimeDirectory, err := openRuntimeDirectoryAt(parent, filepath.Base(runtimePath), runtimePath, false)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return machinePath, closePlannedRuntimeDirectory(parent, parentPath)
		}
		return "", errors.Join(err, closePlannedRuntimeDirectory(parent, parentPath))
	}
	return machinePath, errors.Join(
		closePlannedRuntimeDirectory(runtimeDirectory, runtimePath),
		closePlannedRuntimeDirectory(parent, parentPath),
	)
}

func closePlannedRuntimeDirectory(directory *os.File, path string) error {
	if err := directory.Close(); err != nil {
		return runtimeValidationError(path, "runtime directory cannot be closed", err)
	}
	return nil
}

// openMachineRuntimeDirectory validates the XDG runtime parent and walks the
// QEMU runtime path one component at a time. Holding each parent descriptor
// while opening or creating its child prevents path replacement, and
// O_NOFOLLOW rejects symlinks at every component.
func (c *Live) openMachineRuntimeDirectory(machineID, generation string) (*os.File, string, error) {
	return c.openMachineRuntimeDirectoryMode(machineID, generation, true)
}

func (c *Live) openExistingMachineRuntimeDirectory(machineID, generation string) (*os.File, string, error) {
	return c.openMachineRuntimeDirectoryMode(machineID, generation, false)
}

func (c *Live) openMachineRuntimeDirectoryMode(machineID, generation string, create bool) (*os.File, string, error) {
	machinePath, err := c.machineRuntimePath(machineID, generation)
	if err != nil {
		return nil, "", err
	}
	machineRootPath, err := c.machineRuntimeRootPath(machineID)
	if err != nil {
		return nil, "", err
	}
	runtimePath := filepath.Dir(machineRootPath)

	parentPath := filepath.Dir(runtimePath)
	parent, err := openRuntimeDirectoryPath(parentPath)
	if err != nil {
		return nil, "", err
	}
	if err := validateOwnerOnlyRuntimeDirectory(parent, parentPath); err != nil {
		return nil, "", errors.Join(err, parent.Close())
	}

	runtimeDirectory, err := openRuntimeDirectoryAt(parent, filepath.Base(runtimePath), runtimePath, create)
	if err != nil {
		return nil, "", errors.Join(err, parent.Close())
	}
	if err := parent.Close(); err != nil {
		return nil, "", errors.Join(runtimeValidationError(parentPath, "runtime directory cannot be closed", err), runtimeDirectory.Close())
	}

	machineDirectory, err := openRuntimeDirectoryAt(runtimeDirectory, machineID, machineRootPath, create)
	if err != nil {
		return nil, "", errors.Join(err, runtimeDirectory.Close())
	}
	if err := runtimeDirectory.Close(); err != nil {
		return nil, "", errors.Join(runtimeValidationError(runtimePath, "runtime directory cannot be closed", err), machineDirectory.Close())
	}
	if generation != "" && generation != "legacy" {
		generationDirectory, generationErr := openRuntimeDirectoryAt(machineDirectory, generation, machinePath, create)
		if generationErr != nil {
			return nil, "", errors.Join(generationErr, machineDirectory.Close())
		}
		if err := machineDirectory.Close(); err != nil {
			return nil, "", errors.Join(runtimeValidationError(machineRootPath, "machine runtime directory cannot be closed", err), generationDirectory.Close())
		}
		machineDirectory = generationDirectory
	}
	return machineDirectory, machinePath, nil
}

func openRuntimeDirectoryAt(parent *os.File, name, displayPath string, create bool) (*os.File, error) {
	if create {
		return openOrCreateRuntimeDirectoryAt(parent, name, displayPath)
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		found, exists, typeErr := runtimePathTypeAt(int(parent.Fd()), name)
		if typeErr != nil {
			primary := runtimeValidationError(displayPath, "runtime directory cannot be accessed", err)
			return nil, errors.Join(primary, runtimeValidationError(displayPath, "runtime directory type cannot be inspected", typeErr))
		}
		if exists && found != "directory" {
			return nil, unsafeRuntimeTypeError(displayPath, found)
		}
		return nil, runtimeValidationError(displayPath, "runtime directory cannot be accessed", err)
	}
	directory := os.NewFile(uintptr(fd), displayPath)
	if err := validateOwnerOnlyRuntimeDirectory(directory, displayPath); err != nil {
		return nil, errors.Join(err, directory.Close())
	}
	return directory, nil
}

func openRuntimeDirectoryPath(path string) (*os.File, error) {
	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, runtimeValidationError(path, "runtime directory cannot be accessed", err)
	}
	currentPath := string(filepath.Separator)
	components := strings.Split(strings.TrimPrefix(path, string(filepath.Separator)), string(filepath.Separator))
	for _, component := range components {
		if component == "" {
			continue
		}
		componentPath := filepath.Join(currentPath, component)
		next, openErr := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil {
			found, exists, typeErr := runtimePathTypeAt(fd, component)
			var primary error
			if exists && found != "directory" {
				primary = unsafeRuntimeTypeError(componentPath, found)
			} else {
				primary = runtimeValidationError(componentPath, "runtime directory cannot be accessed", openErr)
			}
			if typeErr != nil {
				primary = errors.Join(primary, runtimeValidationError(componentPath, "runtime directory type cannot be inspected", typeErr))
			}
			return nil, errors.Join(primary, unix.Close(fd))
		}
		if closeErr := unix.Close(fd); closeErr != nil {
			primary := runtimeValidationError(currentPath, "runtime directory cannot be closed", closeErr)
			return nil, errors.Join(primary, unix.Close(next))
		}
		fd = next
		currentPath = componentPath
	}
	return os.NewFile(uintptr(fd), path), nil
}

func openOrCreateRuntimeDirectoryAt(parent *os.File, name, displayPath string) (*os.File, error) {
	created := false
	if err := unix.Mkdirat(int(parent.Fd()), name, runtimeDirectoryMode); err == nil {
		created = true
	} else if !errors.Is(err, unix.EEXIST) {
		return nil, &PathError{Operation: PathCreateRuntimeDirectory, Path: displayPath, Cause: err}
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		found, exists, typeErr := runtimePathTypeAt(int(parent.Fd()), name)
		if typeErr != nil {
			primary := runtimeValidationError(displayPath, "runtime directory cannot be accessed", err)
			return nil, errors.Join(primary, runtimeValidationError(displayPath, "runtime directory type cannot be inspected", typeErr))
		}
		if exists && found != "directory" {
			return nil, unsafeRuntimeTypeError(displayPath, found)
		}
		return nil, runtimeValidationError(displayPath, "runtime directory cannot be accessed", err)
	}
	directory := os.NewFile(uintptr(fd), displayPath)
	if created {
		if err := unix.Fchmod(fd, runtimeDirectoryMode); err != nil {
			primary := &PathError{Operation: PathCreateRuntimeDirectory, Path: displayPath, Cause: err}
			return nil, errors.Join(primary, directory.Close())
		}
	}
	if err := validateOwnerOnlyRuntimeDirectory(directory, displayPath); err != nil {
		return nil, errors.Join(err, directory.Close())
	}
	return directory, nil
}

func validateOwnerOnlyRuntimeDirectory(directory *os.File, displayPath string) error {
	return validateOwnerOnlyRuntimeDirectoryForUID(directory, displayPath, uint32(os.Geteuid())) // #nosec G115 -- Linux user IDs are unsigned 32-bit values
}

func validateOwnerOnlyRuntimeDirectoryForUID(directory *os.File, displayPath string, expectedUID uint32) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(directory.Fd()), &stat); err != nil {
		return runtimeValidationError(displayPath, "runtime directory cannot be inspected", err)
	}
	if stat.Uid != expectedUID {
		reason := fmt.Sprintf("directory owner is %d; expected current user %d", stat.Uid, expectedUID)
		return runtimeValidationError(displayPath, reason, ErrUnsafeRuntimeDirectory)
	}
	permissions := stat.Mode & 0o7777
	if permissions != runtimeDirectoryMode {
		reason := fmt.Sprintf("directory permissions are %04o; expected 0700", permissions)
		return runtimeValidationError(displayPath, reason, ErrUnsafeRuntimeDirectory)
	}
	return nil
}

func removeRuntimeArtifact(directory *os.File, displayDirectory, name, artifact string) error {
	if err := unix.Unlinkat(int(directory.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return &PathError{Operation: PathRemoveRuntimeArtifact, Artifact: artifact, Path: filepath.Join(displayDirectory, name), Cause: err}
	}
	return nil
}

func runtimePathTypeAt(directoryFD int, name string) (string, bool, error) {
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
	case unix.S_IFSOCK:
		return "socket", true, nil
	default:
		return "special file", true, nil
	}
}

func unsafeRuntimeTypeError(path, found string) error {
	return runtimeValidationError(path, "expected a directory; found "+found, ErrUnsafeRuntimeDirectory)
}

func runtimeValidationError(path, reason string, cause error) error {
	return &PathError{Operation: PathValidateRuntimeDirectory, Path: path, Reason: reason, Cause: cause}
}

func singlePathComponent(value string) bool {
	return value != "" && value != "." && value != ".." && filepath.Base(value) == value && !strings.ContainsRune(value, filepath.Separator)
}
