// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package guestenv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	filebackend "github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/fat12"
)

const (
	ConfigDriveName             = "config-drive.img"
	EnvironmentPath             = "/etc/vm/environment"
	FirstBootHook               = "/usr/local/libexec/vm-first-boot"
	SSHAuthorizedKeyEnvironment = "VM_SSH_AUTHORIZED_KEY"
	configDriveSize             = 2 * 1024 * 1024
	maxVariables                = 256
	maxEncodedSize              = 64 * 1024
)

func RenderEnvironment(values map[string]string) (string, error) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var result strings.Builder
	for _, key := range keys {
		value := strings.ReplaceAll(values[key], "'", "'\\''")
		if _, err := fmt.Fprintf(&result, "%s='%s'\n", key, value); err != nil {
			return "", fmt.Errorf("render guest environment: %w", err)
		}
	}
	return result.String(), nil
}

func Validate(values map[string]string) error {
	if len(values) > maxVariables {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "guest environment has too many variables", Fields: []diagnostic.Field{{Label: "received variables", Value: fmt.Sprint(len(values))}, {Label: "maximum variables", Value: fmt.Sprint(maxVariables)}}}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	encodedSize := 0
	for _, name := range keys {
		if name == "" || !isNameStart(name[0]) {
			return invalidEnvironmentName(name)
		}
		for index := 1; index < len(name); index++ {
			if !isNamePart(name[index]) {
				return invalidEnvironmentName(name)
			}
		}
		// Shell quoting preserves LF; YAML normalizes CR and process environments cannot contain NUL.
		if strings.ContainsAny(values[name], "\x00\r") {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "guest environment value contains unsupported characters", Fields: []diagnostic.Field{{Label: "variable", Value: name}, {Label: "unsupported characters", Value: "NUL or carriage return"}}}
		}
		// The rendered NAME='value' line adds four bytes; escaping each
		// apostrophe expands it from one byte to four.
		encodedSize += len(name) + len(values[name]) + 4 + 3*strings.Count(values[name], "'")
		if encodedSize > maxEncodedSize {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "guest environment is too large", Fields: []diagnostic.Field{{Label: "maximum encoded size", Value: fmt.Sprintf("%d bytes", maxEncodedSize)}}}
		}
	}
	return nil
}

func invalidEnvironmentName(name string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "guest environment variable name is invalid", Fields: []diagnostic.Field{{Label: "variable", Value: name}, {Label: "expected", Value: "a shell variable name"}}}
}

func isNameStart(value byte) bool {
	return value == '_' || value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z'
}

func isNamePart(value byte) bool {
	return isNameStart(value) || value >= '0' && value <= '9'
}

func RenderUserData(values map[string]string) (string, error) {
	var result strings.Builder
	write := func(value string) error {
		_, err := result.WriteString(value)
		return err
	}
	for _, value := range []string{"#cloud-config\nwrite_files:\n", "  - path: " + EnvironmentPath + "\n", "    owner: root:root\n", "    permissions: '0600'\n", "    content: |\n"} {
		if err := write(value); err != nil {
			return "", fmt.Errorf("render cloud-init user data: %w", err)
		}
	}
	environment, err := RenderEnvironment(values)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(environment) {
		if err := write("      " + line); err != nil {
			return "", fmt.Errorf("render cloud-init user data: %w", err)
		}
	}
	for _, value := range []string{"runcmd:\n", "  - [sh, -c, 'if [ -x " + FirstBootHook + " ]; then exec " + FirstBootHook + "; fi']\n"} {
		if err := write(value); err != nil {
			return "", fmt.Errorf("render cloud-init user data: %w", err)
		}
	}
	return result.String(), nil
}

func CreateConfigDrive(ctx context.Context, machineDir, machineID string, values map[string]string) (destination string, returnErr error) {
	if len(values) == 0 {
		return "", nil
	}
	if err := Validate(values); err != nil {
		return "", err
	}
	userData, err := RenderUserData(values)
	if err != nil {
		return "", configDriveError(machineID, "render", machineDir, err)
	}
	if err := action.Do(ctx, "create machine config-drive directory", func() error {
		return os.MkdirAll(machineDir, 0o700)
	}); err != nil {
		return "", configDriveError(machineID, "create", machineDir, err)
	}
	temporary, err := os.CreateTemp(machineDir, ".config-drive-*")
	if err != nil {
		return "", configDriveError(machineID, "create", machineDir, err)
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		primary := configDriveError(machineID, "create", temporaryPath, err)
		return "", diagnostic.WithRelated(primary, removeConfigDriveTemporary(temporaryPath))
	}
	if err := os.Remove(temporaryPath); err != nil {
		return "", configDriveError(machineID, "create", temporaryPath, err)
	}
	defer func() {
		if cleanupErr := removeConfigDriveTemporary(temporaryPath); cleanupErr != nil {
			cleanup := configDriveError(machineID, "remove temporary file", temporaryPath, cleanupErr)
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()

	storage, err := filebackend.CreateFromPath(temporaryPath, configDriveSize)
	if err != nil {
		return "", configDriveError(machineID, "create", temporaryPath, err)
	}
	fs, err := fat12.Create(storage, configDriveSize, 0, 512, "CIDATA", true)
	if err != nil {
		primary := configDriveError(machineID, "format filesystem", temporaryPath, err)
		return "", diagnostic.WithRelated(primary, storage.Close())
	}
	files := []struct {
		name, content string
	}{
		{name: "/meta-data", content: "instance-id: vm-" + machineID + "\n"},
		{name: "/user-data", content: userData},
	}
	for _, seedFile := range files {
		file, createErr := fs.OpenFile(seedFile.name, os.O_CREATE|os.O_TRUNC|os.O_RDWR)
		if createErr != nil {
			primary := configDriveError(machineID, configDriveWriteStage(seedFile.name), temporaryPath, createErr)
			return "", diagnostic.WithRelated(primary, storage.Close())
		}
		if _, writeErr := file.Write([]byte(seedFile.content)); writeErr != nil {
			primary := configDriveError(machineID, configDriveWriteStage(seedFile.name), temporaryPath, writeErr)
			return "", diagnostic.WithRelated(primary, file.Close(), storage.Close())
		}
		if closeErr := file.Close(); closeErr != nil {
			primary := configDriveError(machineID, configDriveWriteStage(seedFile.name), temporaryPath, closeErr)
			return "", diagnostic.WithRelated(primary, storage.Close())
		}
	}
	if err := fs.Close(); err != nil {
		primary := configDriveError(machineID, "format filesystem", temporaryPath, err)
		return "", diagnostic.WithRelated(primary, storage.Close())
	}
	if err := storage.Close(); err != nil {
		return "", configDriveError(machineID, "create", temporaryPath, err)
	}
	if err := os.Chmod(temporaryPath, 0o600); err != nil {
		return "", configDriveError(machineID, "protect", temporaryPath, err)
	}
	destination = filepath.Join(machineDir, ConfigDriveName)
	if err := action.Do(ctx, "publish machine config drive", func() error {
		return os.Rename(temporaryPath, destination)
	}); err != nil {
		return "", configDriveError(machineID, "install", destination, err)
	}
	return destination, nil
}

func removeConfigDriveTemporary(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func configDriveWriteStage(path string) string {
	if path == "/meta-data" {
		return "write metadata"
	}
	return "write user data"
}

func configDriveError(machineID, stage, path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine config drive could not be created", Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "stage", Value: stage}, {Label: "expected path", Value: path}}, Cause: cause}
}
