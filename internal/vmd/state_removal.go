// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// RemoveRegisteredStateDirectory verifies that a registered directory is a
// vm state directory without active machine runtimes before recursively
// deleting it. The daemon's canonical global directories are never removable.
func RemoveRegisteredStateDirectory(ctx context.Context, directory string, config vmdconfig.VMDConfig, registryPath string) error {
	return stateDirectoryRemover{
		userHomeDir: os.UserHomeDir,
		removeAll:   os.RemoveAll,
	}.remove(ctx, directory, config, registryPath)
}

type stateDirectoryRemover struct {
	userHomeDir func() (string, error)
	removeAll   func(string) error
}

func (r stateDirectoryRemover) remove(ctx context.Context, directory string, config vmdconfig.VMDConfig, registryPath string) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	directory = filepath.Clean(directory)
	if !filepath.IsAbs(directory) || filepath.Dir(directory) == directory || filepath.Dir(directory) == string(filepath.Separator) {
		return unsafeStateRemoval(directory, "an absolute state directory at least two path components below filesystem root")
	}
	home, err := r.userHomeDir()
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "state directory removal safety could not be verified",
			Fields: []diagnostic.Field{{Label: "state directory", Value: directory}, {Label: "reason", Value: "user home directory is unavailable"}},
			Hint:   "inspect the registered directory and remove it manually", Cause: err,
		}
	}
	homeInside, err := pathContains(directory, filepath.Clean(home))
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "state directory removal safety could not be verified",
			Fields: []diagnostic.Field{{Label: "state directory", Value: directory}, {Label: "user home directory", Value: home}},
			Hint:   "inspect the registered directory and remove it manually", Cause: err,
		}
	}
	if !filepath.IsAbs(home) || homeInside {
		return unsafeStateRemoval(directory, "a state directory that does not contain the user home directory")
	}
	globalStateDirectory := filepath.Join(home, ".local", "state", "vm")
	if base := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(base) {
		globalStateDirectory = filepath.Join(base, "vm")
	}
	if directory == filepath.Clean(globalStateDirectory) {
		return protectedStateRemoval(directory, "the daemon persistent state directory")
	}
	registryPath = filepath.Clean(registryPath)
	registryInside, err := pathContains(directory, registryPath)
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "state directory removal safety could not be verified",
			Fields: []diagnostic.Field{{Label: "state directory", Value: directory}, {Label: "daemon registry", Value: registryPath}},
			Hint:   "inspect the registered directory and remove it manually", Cause: err,
		}
	}
	if registryInside && filepath.Dir(registryPath) != directory {
		return unsafeStateRemoval(directory, "a state directory that does not contain daemon metadata below its top level")
	}
	if registryInside {
		return protectedStateRemoval(directory, "the platform-default state directory owns the daemon registry")
	}

	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		return nil
	}
	if err != nil {
		return stateRemovalAccessError("state directory cannot be inspected for removal", directory, err)
	}
	if !info.IsDir() {
		return unrecognizedStateDirectory(directory, "registered path is not a directory")
	}
	databasePath := filepath.Join(directory, "state.db")
	databaseInfo, err := os.Lstat(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		return unrecognizedStateDirectory(directory, "state.db is missing")
	}
	if err != nil {
		return stateRemovalAccessError("state database cannot be inspected for removal", databasePath, err)
	}
	if !databaseInfo.Mode().IsRegular() {
		return unrecognizedStateDirectory(directory, "state.db is not a regular file")
	}

	store, err := state.New(directory, config)
	if err != nil {
		return err
	}
	machines, inspectErr := store.List(ctx)
	var networks []domain.Network
	if inspectErr == nil {
		networks, inspectErr = store.ListNetworks(ctx)
	}
	var pairs []domain.NetworkPair
	if inspectErr == nil {
		pairs, inspectErr = store.ListNetworkPairs(ctx)
	}
	closeErr := store.Close()
	if inspectErr != nil {
		return diagnostic.WithRelated(inspectErr, closeErr)
	}
	if closeErr != nil {
		return closeErr
	}
	activeMachines := activeMachineDescriptions(machines)
	activeNetworks := activeNetworkDescriptions(networks, pairs)
	if len(activeMachines) != 0 || len(activeNetworks) != 0 {
		fields := []diagnostic.Field{{Label: "state directory", Value: directory}}
		if len(activeMachines) != 0 {
			fields = append(fields, diagnostic.Field{Label: "active machines", Lines: activeMachines})
		}
		if len(activeNetworks) != 0 {
			fields = append(fields, diagnostic.Field{Label: "active networks", Lines: activeNetworks})
		}
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "state directory cannot be removed while runtime state remains",
			Fields: fields,
			Hint:   fmt.Sprintf("stop or reconcile the listed resources using '--state-dir %s', then retry", directory),
		}
	}

	removeAll := r.removeAll
	if removeAll == nil {
		removeAll = os.RemoveAll
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return removeStatePath(context.WithoutCancel(ctx), removeAll, directory)
}

func activeMachineDescriptions(machines []domain.Machine) []string {
	lines := make([]string, 0)
	for _, machine := range machines {
		if machine.State == domain.MachineStopped && machine.Runtime == nil {
			continue
		}
		status := string(machine.State)
		if machine.Runtime != nil {
			status = "runtime " + string(machine.Runtime.Phase)
		}
		id := machine.ID
		if len(id) > 12 {
			id = id[:12]
		}
		lines = append(lines, fmt.Sprintf("%s  %s  %s", id, machine.Name, status))
	}
	return lines
}

func activeNetworkDescriptions(networks []domain.Network, pairs []domain.NetworkPair) []string {
	lines := make([]string, 0)
	for _, network := range networks {
		if network.NamespacePID > 0 {
			lines = append(lines, fmt.Sprintf("network  %s  %s  namespace %d", shortStateResourceID(network.ID), network.Name, network.NamespacePID))
		}
	}
	for _, pair := range pairs {
		if pair.NamespacePID > 0 {
			lines = append(lines, fmt.Sprintf("pair     %s  %s  namespace %d", shortStateResourceID(pair.ID), pair.LocalNetworkName(), pair.NamespacePID))
		}
	}
	return lines
}

func shortStateResourceID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func pathContains(directory, path string) (bool, error) {
	relative, err := filepath.Rel(directory, path)
	if err != nil {
		return false, err
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)), nil
}

func removeStatePath(ctx context.Context, removeAll func(string) error, path string) error {
	err := action.Do(ctx, "remove registered state directory", func() error { return removeAll(path) })
	if err == nil {
		return nil
	}
	return stateRemovalAccessError("state directory could not be removed", path, err)
}

func unsafeStateRemoval(directory, expected string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "registered state directory is unsafe to remove",
		Fields: []diagnostic.Field{{Label: "registered path", Value: directory}, {Label: "expected", Value: expected}},
		Hint:   "inspect the registered directory and remove it manually",
	}
}

func protectedStateRemoval(directory, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "canonical vm state directory cannot be removed",
		Fields: []diagnostic.Field{{Label: "state directory", Value: directory}, {Label: "reason", Value: reason}},
		Hint:   "remove machines and images individually, or use a separate state directory for disposable state",
	}
}

func unrecognizedStateDirectory(directory, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "registered directory is not recognized as vm state",
		Fields: []diagnostic.Field{{Label: "registered path", Value: directory}, {Label: "reason", Value: reason}},
		Hint:   "inspect and remove the directory manually, then retry to remove its stale registration",
	}
}

func stateRemovalAccessError(summary, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{
		Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}},
		Hint: "verify ownership and permissions for the state directory", Cause: cause,
	}
}
