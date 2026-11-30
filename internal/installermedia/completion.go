// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"syscall"

	filebackend "github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/fat32"
	"github.com/diskfs/go-diskfs/partition/gpt"
)

// ErrIncompleteInstallation means on-disk completion metadata cannot establish
// success. An installer may log this and rewrite its validated target. Failure
// to open/read the disk itself is not evidence of an interrupted installation.
var ErrIncompleteInstallation = errors.New("previous installation is incomplete")

// Installed recognizes only this completed operation, not merely this OS version.
// The marker lives on the installed OS's EFI partition, never the read-only medium.
func Installed(path, id string) (installed bool, result error) {
	if err := validateID(id); err != nil {
		return false, err
	}
	file, err := os.Open(path) // #nosec G304 -- The installer supplies its validated target disk, not a path read from the installation marker.
	if err != nil {
		return false, failure("installed disk cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(file)) }()
	fs, found, err := osEFI(file, true)
	if err != nil {
		return false, incompleteInstallation(err)
	}
	if !found {
		return false, nil
	}
	for _, entry := range []struct{ directory, name string }{{".", "NICO"}, {"NICO", "INSTALLED"}} {
		files, err := fs.ReadDir(entry.directory)
		if err != nil {
			return false, incompleteInstallation(failure("installation marker directory cannot be read", err))
		}
		found = false
		for _, file := range files {
			if strings.EqualFold(file.Name(), entry.name) {
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	raw, err := readFile(fs, "/NICO/INSTALLED", 33)
	if err != nil {
		return false, incompleteInstallation(err)
	}
	if len(raw) != 33 || raw[32] != '\n' {
		return false, incompleteInstallation(invalid("installation completion marker is malformed"))
	}
	if err := validateID(string(raw[:32])); err != nil {
		return false, incompleteInstallation(err)
	}
	return string(raw) == id+"\n", nil
}

func incompleteInstallation(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) || errors.Is(err, syscall.EIO) {
		return err
	}
	return errors.Join(ErrIncompleteInstallation, err)
}

// MarkInstalled records completion only after disk writing and verification.
func MarkInstalled(path, id string) (result error) {
	if err := validateID(id); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- The installer supplies its validated target disk for the completion marker.
	if err != nil {
		return failure("installed disk cannot be opened for completion", err)
	}
	defer func() { result = errors.Join(result, closeResource(file)) }()
	fs, found, err := osEFI(file, false)
	if err != nil {
		return err
	}
	if !found {
		return invalid("installed OS has no EFI filesystem for completion tracking")
	}
	if err := fs.Mkdir("/NICO"); err != nil {
		return failure("installation marker directory cannot be created", err)
	}
	if err := writeFile(fs, "/NICO/INSTALLED", bytes.NewBufferString(id+"\n")); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return failure("installation completion cannot be synchronized", err)
	}
	return nil
}

func osEFI(file *os.File, readonly bool) (*fat32.FileSystem, bool, error) {
	signature := make([]byte, 8)
	if _, err := file.ReadAt(signature, 512); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		return nil, false, failure("installed partition signature cannot be read", err)
	}
	if string(signature) != "EFI PART" {
		return nil, false, nil
	}
	table, err := gpt.Read(file, 512, 512)
	if err != nil {
		return nil, false, failure("installed partition table cannot be read", err)
	}
	var selected *gpt.Partition
	for _, partition := range table.Partitions {
		if partition.Type != gpt.EFISystemPartition {
			continue
		}
		if selected != nil {
			return nil, false, invalid("installed OS has multiple EFI partitions")
		}
		selected = partition
	}
	if selected == nil {
		return nil, false, nil
	}
	if selected.Start < 2 || selected.End < selected.Start || selected.End >= math.MaxInt64/512 {
		return nil, false, invalid("installed EFI partition has invalid bounds")
	}
	fs, err := fat32.Read(filebackend.New(file, readonly), int64(selected.End-selected.Start+1)*512, int64(selected.Start)*512, 512) // #nosec G115 -- The bounds check above guarantees positive start and length, each representable as int64 bytes.
	if err != nil {
		return nil, false, failure("installed EFI filesystem cannot be read", err)
	}
	return fs, true, nil
}
