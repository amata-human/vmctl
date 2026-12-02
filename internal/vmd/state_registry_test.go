// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

var errTestStateRemoval = errors.New("state removal failed")

func TestFileStateRegistryPersistsSortedOwnerOnlyDirectories(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config", "vm", "daemon-state-dirs.json")
	registry := &FileStateRegistry{Path: path}
	first := filepath.Join(root, "z-state")
	second := filepath.Join(root, "a-state")
	for _, directory := range []string{first, second, first} {
		if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
			t.Fatal(err)
		}
	}
	directories, err := registry.Directories()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{second, first}; !reflect.DeepEqual(directories, want) {
		t.Fatalf("directories = %#v, want %#v", directories, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("registry permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestFileStateRegistryUpdatesDirectoryConfiguration(t *testing.T) {
	root := t.TempDir()
	registry := &FileStateRegistry{Path: filepath.Join(root, "config", "vm", "daemon-state-dirs.json")}
	directory := filepath.Join(root, "state")
	config := vmdconfig.Default()
	if err := registry.Register(t.Context(), directory, config); err != nil {
		t.Fatal(err)
	}
	config.PowerRequestTimeout = 47 * time.Minute
	if err := registry.Register(t.Context(), directory, config); err != nil {
		t.Fatal(err)
	}
	stored, err := registry.Configuration(directory)
	if err != nil {
		t.Fatal(err)
	}
	if stored != config {
		t.Fatalf("stored configuration = %#v, want %#v", stored, config)
	}
}

func TestFileStateRegistryMigratesReconciliationInterval(t *testing.T) {
	for _, version := range []int{2, 3, 4, 5} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "daemon-state-dirs.json")
			directory := filepath.Join(root, "state")
			old := vmdconfig.Default()
			old.ReconciliationInterval = 0
			old.ImagePackTimeout = 73 * time.Minute
			payload, err := json.Marshal(stateRegistryDocument{Version: stateRegistryVersion, Registrations: []stateRegistration{{Directory: directory, Configuration: configurationSnapshot{Version: version, Value: old}}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, payload, 0600); err != nil {
				t.Fatal(err)
			}
			registry := &FileStateRegistry{Path: path}
			got, err := registry.Configuration(directory)
			if err != nil {
				t.Fatal(err)
			}
			want := old
			want.ReconciliationInterval = 30 * time.Second
			if got != want {
				t.Fatalf("migration changed unrelated settings: got %+v, want %+v", got, want)
			}
			// Persist the upgraded snapshot and make sure a subsequent read
			// retains an explicit interval rather than replacing it with defaults.
			got.ReconciliationInterval = 2 * time.Minute
			if err := registry.Register(t.Context(), directory, got); err != nil {
				t.Fatal(err)
			}
			stored, err := registry.Configuration(directory)
			if err != nil {
				t.Fatal(err)
			}
			if stored != got {
				t.Fatalf("stored configuration = %+v, want %+v", stored, got)
			}
		})
	}
}

func TestFileStateRegistryReadsVersionOneWithDefaults(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon-state-dirs.json")
	directory := filepath.Join(root, "state")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"version\":1,\"directories\":[%q]}\n", directory)), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := &FileStateRegistry{Path: path}
	config, err := registry.Configuration(directory)
	if err != nil {
		t.Fatal(err)
	}
	if config != vmdconfig.Default() {
		t.Fatalf("migrated configuration = %#v, want defaults", config)
	}
}

func TestFileStateRegistryReadsVersionTwoWithDefaultLogLevel(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon-state-dirs.json")
	directory := filepath.Join(root, "state")
	legacyConfig := vmdconfig.Default()
	legacyConfig.LogLevel = ""
	payload, err := json.Marshal(stateRegistryDocument{
		Version: legacyConfiguredStateRegistryVersion,
		Registrations: []stateRegistration{{
			Directory:     directory,
			Configuration: configurationSnapshot{Version: 1, Value: legacyConfig},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(payload, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := &FileStateRegistry{Path: path}
	config, err := registry.Configuration(directory)
	if err != nil {
		t.Fatal(err)
	}
	if config.LogLevel != logging.LevelInfo {
		t.Fatalf("migrated log level = %q, want info", config.LogLevel)
	}
}

func TestFileStateRegistrySerializesConcurrentRegistrations(t *testing.T) {
	root := t.TempDir()
	registry := &FileStateRegistry{Path: filepath.Join(root, "config", "vm", "daemon-state-dirs.json")}
	const count = 16
	errorsByRegistration := make(chan error, count)
	want := make([]string, 0, count)
	var registrations sync.WaitGroup
	registrations.Add(count)
	for index := 0; index < count; index++ {
		directory := filepath.Join(root, fmt.Sprintf("state-%02d", index))
		want = append(want, directory)
		go func() {
			defer registrations.Done()
			errorsByRegistration <- registry.Register(t.Context(), directory, vmdconfig.Default())
		}()
	}
	registrations.Wait()
	close(errorsByRegistration)
	for err := range errorsByRegistration {
		if err != nil {
			t.Fatalf("Register() error = %v", err)
		}
	}

	directories, err := registry.Directories()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(directories, want) {
		t.Fatalf("directories = %#v, want %#v", directories, want)
	}
}

func TestFileStateRegistryListsAndSelectsDefaultByNameIDAndPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config", "vm", "daemon-state-dirs.json")
	registry := &FileStateRegistry{Path: path}
	alpha := filepath.Join(root, "alpha")
	beta := filepath.Join(root, "beta")
	for _, directory := range []string{beta, alpha} {
		if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
			t.Fatal(err)
		}
	}

	states, err := registry.States()
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states[0].Name != "alpha" || states[0].Directory != alpha || states[0].Default || states[1].Name != "beta" || states[1].Directory != beta || states[1].Default {
		t.Fatalf("states = %#v", states)
	}
	if states[0].ID == "" || states[0].ID == states[1].ID {
		t.Fatalf("state IDs = %q, %q", states[0].ID, states[1].ID)
	}

	selected, err := registry.SetDefault(t.Context(), "beta")
	if err != nil {
		t.Fatal(err)
	}
	if selected.Directory != beta || !selected.Default {
		t.Fatalf("selected state = %#v", selected)
	}
	reloaded := &FileStateRegistry{Path: path}
	defaultDirectory, ok, err := reloaded.DefaultDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || defaultDirectory != beta {
		t.Fatalf("default directory = %q, %t; want %q, true", defaultDirectory, ok, beta)
	}
	updatedConfig := vmdconfig.Default()
	updatedConfig.PowerRequestTimeout = 17 * time.Minute
	if err := reloaded.Register(t.Context(), beta, updatedConfig); err != nil {
		t.Fatal(err)
	}
	defaultDirectory, ok, err = reloaded.DefaultDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || defaultDirectory != beta {
		t.Fatalf("default after registration update = %q, %t; want %q, true", defaultDirectory, ok, beta)
	}

	selected, err = reloaded.SetDefault(t.Context(), states[0].ID[:12])
	if err != nil {
		t.Fatal(err)
	}
	if selected.Directory != alpha {
		t.Fatalf("state selected by ID = %#v, want %q", selected, alpha)
	}
	selected, err = reloaded.SetDefault(t.Context(), beta)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Directory != beta {
		t.Fatalf("state selected by path = %#v, want %q", selected, beta)
	}

	stable, err := reloaded.States()
	if err != nil {
		t.Fatal(err)
	}
	if stable[0].ID != states[0].ID || stable[1].ID != states[1].ID {
		t.Fatalf("reloaded state IDs = %q, %q; want %q, %q", stable[0].ID, stable[1].ID, states[0].ID, states[1].ID)
	}
}

func TestFileStateRegistryRejectsAmbiguousDefaultName(t *testing.T) {
	root := t.TempDir()
	registry := &FileStateRegistry{Path: filepath.Join(root, "daemon-state-dirs.json")}
	for _, directory := range []string{filepath.Join(root, "one", "state"), filepath.Join(root, "two", "state")} {
		if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
			t.Fatal(err)
		}
	}
	_, err := registry.SetDefault(t.Context(), "state")
	if err == nil {
		t.Fatal("SetDefault() error = nil, want ambiguous state name")
	}
	states, statesErr := registry.States()
	if statesErr != nil {
		t.Fatal(statesErr)
	}
	want := "daemon state directory reference is ambiguous\n" +
		"  requested state: state\n" +
		"  matches:\n" +
		fmt.Sprintf("    %.12s  %s\n", states[0].ID, states[0].Directory) +
		fmt.Sprintf("    %.12s  %s\n", states[1].ID, states[1].Directory) +
		"  hint: use the complete path or a longer state ID prefix"
	if err.Error() != want {
		t.Fatalf("SetDefault() error = %q, want %q", err, want)
	}

	_, err = registry.SetDefault(t.Context(), "missing")
	if err == nil {
		t.Fatal("SetDefault() error = nil, want missing state")
	}
	want = "daemon state directory is not registered\n" +
		"  requested state: missing\n" +
		"  hint: run 'vm state list' to see registered state directories"
	if err.Error() != want {
		t.Fatalf("SetDefault() missing error = %q, want %q", err, want)
	}
}

func TestFileStateRegistryRemovesByIDAndClearsDefault(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config", "vm", "daemon-state-dirs.json")
	registry := &FileStateRegistry{Path: path}
	alpha := filepath.Join(root, "alpha")
	beta := filepath.Join(root, "beta")
	config := vmdconfig.Default()
	config.PowerRequestTimeout = 29 * time.Minute
	if err := registry.Register(t.Context(), alpha, vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(t.Context(), beta, config); err != nil {
		t.Fatal(err)
	}
	states, err := registry.States()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.SetDefault(t.Context(), states[1].ID); err != nil {
		t.Fatal(err)
	}

	called := false
	removed, err := registry.Remove(t.Context(), states[1].ID[:12], func(_ context.Context, directory string, received vmdconfig.VMDConfig, registryPath string) error {
		called = true
		if directory != beta || received != config || registryPath != path {
			t.Fatalf("removal input = %q, %#v, %q", directory, received, registryPath)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called || removed.Directory != beta {
		t.Fatalf("removal called = %t, removed = %#v", called, removed)
	}
	remaining, err := registry.States()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].Directory != alpha || remaining[0].Default {
		t.Fatalf("remaining states = %#v", remaining)
	}
	if directory, ok, err := registry.DefaultDirectory(); err != nil || ok || directory != "" {
		t.Fatalf("default after removal = %q, %t, %v", directory, ok, err)
	}
}

func TestFileStateRegistryRemovalFailurePreservesRegistration(t *testing.T) {
	root := t.TempDir()
	registry := &FileStateRegistry{Path: filepath.Join(root, "daemon-state-dirs.json")}
	directory := filepath.Join(root, "state")
	if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	states, err := registry.States()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.SetDefault(t.Context(), states[0].ID); err != nil {
		t.Fatal(err)
	}
	_, err = registry.Remove(t.Context(), states[0].ID, func(context.Context, string, vmdconfig.VMDConfig, string) error {
		return errTestStateRemoval
	})
	if !errors.Is(err, errTestStateRemoval) {
		t.Fatalf("Remove() error = %v, want test removal failure", err)
	}
	remaining, statesErr := registry.States()
	if statesErr != nil {
		t.Fatal(statesErr)
	}
	if len(remaining) != 1 || remaining[0].Directory != directory || !remaining[0].Default {
		t.Fatalf("states after failed removal = %#v", remaining)
	}
}

func TestFileStateRegistryCanceledRemovalPreservesRegistration(t *testing.T) {
	root := t.TempDir()
	registry := &FileStateRegistry{Path: filepath.Join(root, "daemon-state-dirs.json")}
	directory := filepath.Join(root, "state")
	if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	states, err := registry.States()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = registry.Remove(ctx, states[0].ID, func(context.Context, string, vmdconfig.VMDConfig, string) error {
		t.Fatal("removal callback called after cancellation")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Remove() error = %v, want context cancellation", err)
	}
	remaining, statesErr := registry.States()
	if statesErr != nil {
		t.Fatal(statesErr)
	}
	if len(remaining) != 1 || remaining[0].Directory != directory {
		t.Fatalf("states after canceled removal = %#v", remaining)
	}
}

func TestFileStateRegistryRemovalRequiresID(t *testing.T) {
	root := t.TempDir()
	registry := &FileStateRegistry{Path: filepath.Join(root, "daemon-state-dirs.json")}
	directory := filepath.Join(root, "state")
	if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	called := false
	for _, target := range []string{"state", directory} {
		_, err := registry.Remove(t.Context(), target, func(context.Context, string, vmdconfig.VMDConfig, string) error {
			called = true
			return nil
		})
		want := "daemon state ID is not registered\n" +
			"  requested state ID: " + target + "\n" +
			"  hint: run 'vm state list' and retry with a listed state ID"
		if err == nil || err.Error() != want {
			t.Fatalf("Remove(%q) error = %q, want %q", target, err, want)
		}
	}
	if called {
		t.Fatal("removal callback called for a non-ID target")
	}
}

func TestResolveRegisteredStateIDRejectsAmbiguousPrefix(t *testing.T) {
	states := []RegisteredState{
		{ID: "abcdef01-0000-4000-8000-000000000000", Directory: "/state/alpha"},
		{ID: "abcdef02-0000-4000-8000-000000000000", Directory: "/state/beta"},
	}
	_, err := resolveRegisteredStateID("abcdef", states)
	want := "daemon state ID is ambiguous\n" +
		"  requested state ID: abcdef\n" +
		"  matches:\n" +
		"    abcdef01-000  /state/alpha\n" +
		"    abcdef02-000  /state/beta\n" +
		"  hint: retry with a longer state ID prefix"
	if err == nil || err.Error() != want {
		t.Fatalf("resolveRegisteredStateID() error = %q, want %q", err, want)
	}
}

func TestFileStateRegistryMigratesCompressionDefaults(t *testing.T) {
	for _, registryVersion := range []int{legacyConfiguredStateRegistryVersion, legacySnapshotStateRegistryVersion, stateRegistryVersion} {
		t.Run(fmt.Sprint(registryVersion), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "daemon-state-dirs.json")
			directory := filepath.Join(root, "state")
			old := vmdconfig.Default()
			old.Compression = compress.Settings{}
			old.ImagePackTimeout = 73 * time.Minute
			version := 2
			if registryVersion == legacyConfiguredStateRegistryVersion {
				version = 1
			}
			payload, err := json.Marshal(stateRegistryDocument{Version: registryVersion, Registrations: []stateRegistration{{Directory: directory, Configuration: configurationSnapshot{Version: version, Value: old}}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, payload, 0600); err != nil {
				t.Fatal(err)
			}
			registry := &FileStateRegistry{Path: path}
			got, err := registry.Configuration(directory)
			if err != nil {
				t.Fatal(err)
			}
			want := old
			want.Compression = compress.Default()
			if got != want {
				t.Fatalf("migration lost settings: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestFileStateRegistryMigratesCaptureWorkers(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon-state-dirs.json")
	directory := filepath.Join(root, "state")
	old := vmdconfig.Default()
	old.SnapshotCaptureWorkers = 0
	old.Compression.Level = "better"
	payload, err := json.Marshal(stateRegistryDocument{Version: stateRegistryVersion, Registrations: []stateRegistration{{Directory: directory, Configuration: configurationSnapshot{Version: 3, Value: old}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := (&FileStateRegistry{Path: path}).Configuration(directory)
	if err != nil {
		t.Fatal(err)
	}
	want := old
	want.SnapshotCaptureWorkers = 2
	if got != want {
		t.Fatalf("migration changed other settings or lost workers: %+v", got)
	}
}

func TestFileStateRegistryMigratesMigrationBandwidth(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon-state-dirs.json")
	directory := filepath.Join(root, "state")
	old := vmdconfig.Default()
	old.SnapshotMigrationBandwidthMiB = 0
	old.SnapshotCaptureWorkers = 3
	old.Compression.Level = "better"
	payload, err := json.Marshal(stateRegistryDocument{Version: stateRegistryVersion, Registrations: []stateRegistration{{Directory: directory, Configuration: configurationSnapshot{Version: 4, Value: old}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := (&FileStateRegistry{Path: path}).Configuration(directory)
	if err != nil {
		t.Fatal(err)
	}
	want := old
	want.SnapshotMigrationBandwidthMiB = 1024
	if got != want {
		t.Fatalf("migration changed unrelated settings: %+v", got)
	}
}
