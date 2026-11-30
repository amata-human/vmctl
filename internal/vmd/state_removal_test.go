// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestRemoveRegisteredStateDirectoryRemovesStoppedState(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "state")
	store := state.MustNew(directory)
	if err := store.Add(t.Context(), domain.Machine{ID: "stopped-machine", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "extra"), []byte("remove me"), 0o600); err != nil {
		t.Fatal(err)
	}

	remover := stateDirectoryRemover{userHomeDir: func() (string, error) { return root, nil }, removeAll: os.RemoveAll}
	if err := remover.remove(t.Context(), directory, vmdconfig.Default(), filepath.Join(root, "registry.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed directory stat error = %v, want not exist", err)
	}
}

func TestRemoveRegisteredStateDirectoryRefusesMachineRuntimeState(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "state")
	store := state.MustNew(directory)
	transitional := domain.Machine{
		ID: "1234567890abcdef", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{Generation: "generation", Phase: domain.RuntimeCleaning},
	}
	if err := store.Add(t.Context(), transitional); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "abcdef1234567890", Name: "running", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	remover := stateDirectoryRemover{userHomeDir: func() (string, error) { return root, nil }, removeAll: os.RemoveAll}
	err := remover.remove(t.Context(), directory, vmdconfig.Default(), filepath.Join(root, "registry.json"))
	want := "state directory cannot be removed while runtime state remains\n" +
		"  state directory: " + directory + "\n" +
		"  active machines:\n" +
		"    1234567890ab  node  runtime cleaning\n" +
		"    abcdef123456  running  running\n" +
		"  hint: stop or reconcile the listed resources using '--state-dir " + directory + "', then retry"
	if err == nil || err.Error() != want {
		t.Fatalf("remove() error = %q, want %q", err, want)
	}
	if _, statErr := os.Stat(directory); statErr != nil {
		t.Fatalf("refused directory was changed: %v", statErr)
	}
}

func TestRemoveRegisteredStateDirectoryRefusesNetworkRuntimeState(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "state")
	store := state.MustNew(directory)
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "abcdef1234567890", Name: "lab", NamespacePID: 4242}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	remover := stateDirectoryRemover{userHomeDir: func() (string, error) { return root, nil }, removeAll: os.RemoveAll}
	err := remover.remove(t.Context(), directory, vmdconfig.Default(), filepath.Join(root, "registry.json"))
	want := "state directory cannot be removed while runtime state remains\n" +
		"  state directory: " + directory + "\n" +
		"  active networks:\n" +
		"    network  abcdef123456  lab  namespace 4242\n" +
		"  hint: stop or reconcile the listed resources using '--state-dir " + directory + "', then retry"
	if err == nil || err.Error() != want {
		t.Fatalf("remove() error = %q, want %q", err, want)
	}
	if _, statErr := os.Stat(directory); statErr != nil {
		t.Fatalf("refused directory was changed: %v", statErr)
	}
}

func TestRemoveRegisteredStateDirectoryUnregistersMissingPath(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "missing")
	remover := stateDirectoryRemover{userHomeDir: func() (string, error) { return root, nil }, removeAll: func(string) error {
		t.Fatal("removeAll called for a missing state directory")
		return nil
	}}
	if err := remover.remove(t.Context(), directory, vmdconfig.Default(), filepath.Join(root, "registry.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveRegisteredStateDirectoryRefusesUnrecognizedDirectory(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "not-state")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(directory, "keep")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	remover := stateDirectoryRemover{userHomeDir: func() (string, error) { return root, nil }, removeAll: os.RemoveAll}
	err := remover.remove(t.Context(), directory, vmdconfig.Default(), filepath.Join(root, "registry.json"))
	want := "registered directory is not recognized as vm state\n" +
		"  registered path: " + directory + "\n" +
		"  reason: state.db is missing\n" +
		"  hint: inspect and remove the directory manually, then retry to remove its stale registration"
	if err == nil || err.Error() != want {
		t.Fatalf("remove() error = %q, want %q", err, want)
	}
	if _, statErr := os.Stat(sentinel); statErr != nil {
		t.Fatalf("sentinel after refusal: %v", statErr)
	}
}

func TestRemoveRegisteredStateDirectoryProtectsUserHomeAncestor(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home", "user")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	called := false
	remover := stateDirectoryRemover{
		userHomeDir: func() (string, error) { return home, nil },
		removeAll:   func(string) error { called = true; return nil },
	}
	err := remover.remove(t.Context(), filepath.Dir(home), vmdconfig.Default(), filepath.Join(home, ".config", "vm", "registry.json"))
	if err == nil || !strings.Contains(err.Error(), "registered state directory is unsafe to remove") {
		t.Fatalf("remove() error = %v, want unsafe path", err)
	}
	if called {
		t.Fatal("removeAll called for user home ancestor")
	}
}

func TestRemoveRegisteredStateDirectoryProtectsPlatformDefault(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "state")
	store := state.MustNew(directory)
	if _, err := store.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	registryPath := filepath.Join(directory, "daemon-state-dirs.json")
	if err := os.WriteFile(registryPath, []byte("registry"), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	remover := stateDirectoryRemover{
		userHomeDir: func() (string, error) { return root, nil },
		removeAll:   func(string) error { called = true; return nil },
	}
	err := remover.remove(t.Context(), directory, vmdconfig.Default(), registryPath)
	want := "canonical vm state directory cannot be removed\n" +
		"  state directory: " + directory + "\n" +
		"  reason: the platform-default state directory owns the daemon registry\n" +
		"  hint: remove machines and images individually, or use a separate state directory for disposable state"
	if err == nil || err.Error() != want {
		t.Fatalf("remove() error = %q, want %q", err, want)
	}
	if called {
		t.Fatal("removeAll called for the platform-default state directory")
	}
	if _, statErr := os.Stat(filepath.Join(directory, "state.db")); statErr != nil {
		t.Fatalf("platform-default state directory was changed: %v", statErr)
	}
}

func TestRemoveRegisteredStateDirectoryProtectsDaemonPersistentState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "")
	directory := filepath.Join(root, ".local", "state", "vm")
	called := false
	remover := stateDirectoryRemover{
		userHomeDir: func() (string, error) { return root, nil },
		removeAll:   func(string) error { called = true; return nil },
	}
	err := remover.remove(t.Context(), directory, vmdconfig.Default(), filepath.Join(root, "config", "vm", "daemon-state-dirs.json"))
	want := "canonical vm state directory cannot be removed\n" +
		"  state directory: " + directory + "\n" +
		"  reason: the daemon persistent state directory\n" +
		"  hint: remove machines and images individually, or use a separate state directory for disposable state"
	if err == nil || err.Error() != want {
		t.Fatalf("remove() error = %q, want %q", err, want)
	}
	if called {
		t.Fatal("removeAll called for the daemon persistent state directory")
	}
}
