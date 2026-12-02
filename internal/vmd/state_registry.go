// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

const (
	legacyStateRegistryVersion           = 1
	legacyConfiguredStateRegistryVersion = 2
	legacySnapshotStateRegistryVersion   = 3
	stateRegistryVersion                 = 4
)

type StateRegistry interface {
	Register(context.Context, string, vmdconfig.VMDConfig) error
	Directories() ([]string, error)
}

type StateConfigurationRegistry interface {
	Configuration(string) (vmdconfig.VMDConfig, error)
}

type StateManagementRegistry interface {
	States() ([]RegisteredState, error)
	SetDefault(context.Context, string) (RegisteredState, error)
	Remove(context.Context, string, StateRemoval) (RegisteredState, error)
}

type StateRemoval func(context.Context, string, vmdconfig.VMDConfig, string) error

type RegisteredState struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Directory string `json:"directory"`
	Default   bool   `json:"default"`
}

type FileStateRegistry struct {
	Path          string
	UserConfigDir func() (string, error)
	mu            sync.Mutex
}

type stateRegistryDocument struct {
	Version       int                 `json:"version"`
	Default       string              `json:"default,omitempty"`
	Directories   []string            `json:"directories,omitempty"`
	Registrations []stateRegistration `json:"registrations,omitempty"`
}

type stateRegistration struct {
	Directory     string                `json:"directory"`
	Configuration configurationSnapshot `json:"configuration"`
}

func NewFileStateRegistry() *FileStateRegistry {
	return &FileStateRegistry{UserConfigDir: os.UserConfigDir}
}

func (r *FileStateRegistry) Register(ctx context.Context, directory string, config vmdconfig.VMDConfig) (returnErr error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if config == (vmdconfig.VMDConfig{}) {
		config = vmdconfig.Default()
	}
	if err := config.Validate(); err != nil {
		return err
	}
	snapshot, err := newConfigurationSnapshot(config)
	if err != nil {
		return err
	}
	absolute, err := filepath.Abs(directory)
	if err != nil || !filepath.IsAbs(absolute) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state directory is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: directory}, {Label: "expected", Value: "an absolute path"}}, Cause: err}
	}
	document, err := r.document()
	if err != nil {
		return err
	}
	registrations := document.Registrations
	absolute = filepath.Clean(absolute)
	changed := false
	for index := range registrations {
		if registrations[index].Directory == absolute {
			if registrations[index].Configuration == snapshot {
				return nil
			}
			registrations[index].Configuration = snapshot
			changed = true
			break
		}
	}
	if !changed {
		registrations = append(registrations, stateRegistration{Directory: absolute, Configuration: snapshot})
	}
	sort.Slice(registrations, func(left, right int) bool {
		return registrations[left].Directory < registrations[right].Directory
	})
	document.Version = stateRegistryVersion
	document.Directories = nil
	document.Registrations = registrations
	return r.write(ctx, document)
}

func (r *FileStateRegistry) write(ctx context.Context, document stateRegistryDocument) (returnErr error) {
	payload, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "daemon state registry cannot be encoded", Cause: err}
	}
	payload = append(payload, '\n')
	path, err := r.path()
	if err != nil {
		return err
	}
	if err := action.Do(ctx, "create daemon state registry directory", func() error {
		return os.MkdirAll(filepath.Dir(path), 0o700)
	}); err != nil {
		return registryAccessError("daemon state registry directory cannot be created", path, err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".daemon-state-dirs-*")
	if err != nil {
		return registryAccessError("daemon state registry cannot be created", path, err)
	}
	temporaryPath := temporary.Name()
	committed := false
	defer func() {
		if !committed {
			removeErr := action.Do(context.WithoutCancel(ctx), "remove temporary daemon state registry", func() error {
				return os.Remove(temporaryPath)
			})
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				cleanup := registryAccessError("temporary daemon state registry cannot be removed", temporaryPath, removeErr)
				if returnErr == nil {
					returnErr = cleanup
				} else {
					returnErr = diagnostic.WithRelated(returnErr, cleanup)
				}
			}
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return errors.Join(registryAccessError("daemon state registry cannot be protected", path, err), temporary.Close())
	}
	if _, err := temporary.Write(payload); err != nil {
		return errors.Join(registryAccessError("daemon state registry cannot be written", path, err), temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		return errors.Join(registryAccessError("daemon state registry cannot be synchronized", path, err), temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		return registryAccessError("daemon state registry cannot be closed", path, err)
	}
	if err := action.Do(ctx, "publish daemon state registry", func() error {
		return os.Rename(temporaryPath, path)
	}); err != nil {
		return registryAccessError("daemon state registry cannot be installed", path, err)
	}
	committed = true
	if err := action.Do(ctx, "sync daemon state registry", func() error {
		return syncParentDirectory(path)
	}); err != nil {
		return registryAccessError("daemon state registry cannot be synchronized", path, err)
	}
	return nil
}

func (r *FileStateRegistry) Directories() ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	registrations, err := r.registrations()
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(registrations))
	for _, registration := range registrations {
		result = append(result, registration.Directory)
	}
	return result, nil
}

func (r *FileStateRegistry) States() ([]RegisteredState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	document, err := r.document()
	if err != nil {
		return nil, err
	}
	return registeredStates(document), nil
}

func (r *FileStateRegistry) SetDefault(ctx context.Context, target string) (RegisteredState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	document, err := r.document()
	if err != nil {
		return RegisteredState{}, err
	}
	selected, err := resolveRegisteredState(target, registeredStates(document))
	if err != nil {
		return RegisteredState{}, err
	}
	document.Version = stateRegistryVersion
	document.Directories = nil
	document.Default = selected.Directory
	if err := r.write(ctx, document); err != nil {
		return RegisteredState{}, err
	}
	selected.Default = true
	return selected, nil
}

func (r *FileStateRegistry) DefaultDirectory() (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	document, err := r.document()
	if err != nil {
		return "", false, err
	}
	if document.Default == "" {
		return "", false, nil
	}
	return document.Default, true, nil
}

func (r *FileStateRegistry) Remove(ctx context.Context, id string, remove StateRemoval) (RegisteredState, error) {
	if remove == nil {
		return RegisteredState{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "daemon state removal is unavailable"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	document, err := r.document()
	if err != nil {
		return RegisteredState{}, err
	}
	states := registeredStates(document)
	selected, err := resolveRegisteredStateID(id, states)
	if err != nil {
		return RegisteredState{}, err
	}
	var config vmdconfig.VMDConfig
	for _, registration := range document.Registrations {
		if registration.Directory == selected.Directory {
			config = registration.Configuration.Value
			break
		}
	}
	registryPath, err := r.path()
	if err != nil {
		return RegisteredState{}, err
	}
	if err := context.Cause(ctx); err != nil {
		return RegisteredState{}, err
	}
	if err := remove(ctx, selected.Directory, config, registryPath); err != nil {
		return RegisteredState{}, err
	}
	registrations := make([]stateRegistration, 0, len(document.Registrations)-1)
	for _, registration := range document.Registrations {
		if registration.Directory != selected.Directory {
			registrations = append(registrations, registration)
		}
	}
	document.Version = stateRegistryVersion
	document.Directories = nil
	document.Registrations = registrations
	if document.Default == selected.Directory {
		document.Default = ""
	}
	if err := r.write(context.WithoutCancel(ctx), document); err != nil {
		return RegisteredState{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "state directory was removed but its daemon registration could not be removed",
			Fields: []diagnostic.Field{{Label: "removed path", Value: selected.Directory}},
			Hint:   "retry the same state removal command to remove the stale registration", Cause: err,
		}
	}
	return selected, nil
}

func (r *FileStateRegistry) Configuration(directory string) (vmdconfig.VMDConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return vmdconfig.VMDConfig{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state directory is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: directory}}, Cause: err}
	}
	registrations, err := r.registrations()
	if err != nil {
		return vmdconfig.VMDConfig{}, err
	}
	for _, registration := range registrations {
		if registration.Directory == filepath.Clean(absolute) {
			return registration.Configuration.Value, nil
		}
	}
	return vmdconfig.VMDConfig{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "daemon state directory is not registered", Fields: []diagnostic.Field{{Label: "state directory", Value: filepath.Clean(absolute)}}}
}

func (r *FileStateRegistry) registrations() ([]stateRegistration, error) {
	document, err := r.document()
	if err != nil {
		return nil, err
	}
	return document.Registrations, nil
}

func (r *FileStateRegistry) document() (stateRegistryDocument, error) {
	path, err := r.path()
	if err != nil {
		return stateRegistryDocument{}, err
	}
	payload, err := os.ReadFile(path) // #nosec G304 -- path resolves to the fixed per-user daemon registry file
	if errors.Is(err, os.ErrNotExist) {
		return stateRegistryDocument{Version: stateRegistryVersion}, nil
	}
	if err != nil {
		return stateRegistryDocument{}, registryAccessError("daemon state registry cannot be read", path, err)
	}
	var document stateRegistryDocument
	if err := json.Unmarshal(payload, &document); err != nil {
		return stateRegistryDocument{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state registry is invalid", Fields: []diagnostic.Field{{Label: "source", Value: path}}, Hint: "remove the registry and run one vm command for each required state directory", Cause: err}
	}
	var registrations []stateRegistration
	switch document.Version {
	case legacyStateRegistryVersion:
		document.Default = ""
		defaults, snapshotErr := newConfigurationSnapshot(vmdconfig.Default())
		if snapshotErr != nil {
			return stateRegistryDocument{}, snapshotErr
		}
		for _, directory := range document.Directories {
			registrations = append(registrations, stateRegistration{Directory: directory, Configuration: defaults})
		}
	case legacyConfiguredStateRegistryVersion:
		document.Default = ""
		registrations = document.Registrations
		for index := range registrations {
			if registrations[index].Configuration.Version != 1 {
				return stateRegistryDocument{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "daemon state registry version does not match", Fields: []diagnostic.Field{{Label: "source", Value: path}}, Hint: "restart vm-daemon.service with the current vm executable"}
			}
			if registrations[index].Configuration.Value.LogLevel == "" {
				registrations[index].Configuration.Value.LogLevel = vmdconfig.Default().LogLevel
			}
			registrations[index].Configuration.Value.Compression = vmdconfig.Default().Compression
			registrations[index].Configuration.Version = 3
		}
	case legacySnapshotStateRegistryVersion:
		document.Default = ""
		registrations = document.Registrations
	case stateRegistryVersion:
		registrations = document.Registrations
	default:
		return stateRegistryDocument{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "daemon state registry version does not match", Fields: []diagnostic.Field{{Label: "source", Value: path}}, Hint: "restart vm-daemon.service with the current vm executable"}
	}
	seen := make(map[string]struct{}, len(registrations))
	result := make([]stateRegistration, 0, len(registrations))
	for _, registration := range registrations {
		// Persisted version-2 configurations predate artifact compression settings.
		// Upgrade only stored snapshots; wire requests still require a matching version.
		if registration.Configuration.Version == 2 {
			registration.Configuration.Value.Compression = vmdconfig.Default().Compression
			registration.Configuration.Version = 3
		}
		if registration.Configuration.Version == 3 {
			registration.Configuration.Value.SnapshotCaptureWorkers = vmdconfig.Default().SnapshotCaptureWorkers
			registration.Configuration.Version = 4
		}
		if registration.Configuration.Version == 4 {
			registration.Configuration.Value.SnapshotMigrationBandwidthMiB = vmdconfig.Default().SnapshotMigrationBandwidthMiB
			registration.Configuration.Version = 5
		}
		if registration.Configuration.Version == 5 {
			registration.Configuration.Value.ReconciliationInterval = vmdconfig.Default().ReconciliationInterval
			registration.Configuration.Version = configurationSnapshotVersion
		}
		directory := registration.Directory
		if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory {
			return stateRegistryDocument{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state registry is invalid", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "invalid directory", Value: directory}}, Hint: "remove the registry and run one vm command for each required state directory"}
		}
		if _, duplicate := seen[directory]; duplicate {
			continue
		}
		if err := registration.Configuration.validate(); err != nil {
			return stateRegistryDocument{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state registry is invalid", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "state directory", Value: directory}}, Hint: "run one vm command for the state directory to refresh its configuration", Cause: err}
		}
		seen[directory] = struct{}{}
		result = append(result, registration)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].Directory < result[right].Directory })
	if document.Default != "" {
		if !filepath.IsAbs(document.Default) || filepath.Clean(document.Default) != document.Default {
			return stateRegistryDocument{}, invalidRegistryDefault(path, document.Default)
		}
		registered := false
		for _, registration := range result {
			if registration.Directory == document.Default {
				registered = true
				break
			}
		}
		if !registered {
			return stateRegistryDocument{}, invalidRegistryDefault(path, document.Default)
		}
	}
	document.Registrations = result
	document.Directories = nil
	return document, nil
}

func registeredStates(document stateRegistryDocument) []RegisteredState {
	states := make([]RegisteredState, 0, len(document.Registrations))
	for _, registration := range document.Registrations {
		states = append(states, RegisteredState{
			ID: stateDirectoryID(registration.Directory), Name: filepath.Base(registration.Directory),
			Directory: registration.Directory, Default: registration.Directory == document.Default,
		})
	}
	return states
}

func stateDirectoryID(directory string) string {
	digest := sha256.Sum256([]byte(directory))
	digest[6] = (digest[6] & 0x0f) | 0x50
	digest[8] = (digest[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", digest[0:4], digest[4:6], digest[6:8], digest[8:10], digest[10:16])
}

func resolveRegisteredState(target string, states []RegisteredState) (RegisteredState, error) {
	if strings.TrimSpace(target) == "" {
		return RegisteredState{}, stateTargetNotFound(target)
	}
	if filepath.IsAbs(target) {
		clean := filepath.Clean(target)
		for _, state := range states {
			if state.Directory == clean {
				return state, nil
			}
		}
		return RegisteredState{}, stateTargetNotFound(target)
	}
	var exact []RegisteredState
	for _, state := range states {
		if state.Name == target || strings.EqualFold(state.ID, target) {
			exact = append(exact, state)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return RegisteredState{}, ambiguousStateTarget(target, exact)
	}
	prefix := strings.ToLower(target)
	var matches []RegisteredState
	for _, state := range states {
		if strings.HasPrefix(strings.ToLower(state.ID), prefix) {
			matches = append(matches, state)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return RegisteredState{}, ambiguousStateTarget(target, matches)
	}
	return RegisteredState{}, stateTargetNotFound(target)
}

func resolveRegisteredStateID(target string, states []RegisteredState) (RegisteredState, error) {
	if strings.TrimSpace(target) == "" {
		return RegisteredState{}, stateIDNotFound(target)
	}
	prefix := strings.ToLower(target)
	var matches []RegisteredState
	for _, state := range states {
		if strings.HasPrefix(strings.ToLower(state.ID), prefix) {
			matches = append(matches, state)
		}
	}
	switch len(matches) {
	case 0:
		return RegisteredState{}, stateIDNotFound(target)
	case 1:
		return matches[0], nil
	default:
		return RegisteredState{}, ambiguousStateID(target, matches)
	}
}

func stateIDNotFound(target string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeNotFound, Summary: "daemon state ID is not registered",
		Fields: []diagnostic.Field{{Label: "requested state ID", Value: target}},
		Hint:   "run 'vm state list' and retry with a listed state ID",
	}
}

func ambiguousStateID(target string, matches []RegisteredState) error {
	lines := make([]string, 0, len(matches))
	for _, match := range matches {
		lines = append(lines, fmt.Sprintf("%.12s  %s", match.ID, match.Directory))
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "daemon state ID is ambiguous",
		Fields: []diagnostic.Field{{Label: "requested state ID", Value: target}, {Label: "matches", Lines: lines}},
		Hint:   "retry with a longer state ID prefix",
	}
}

func stateTargetNotFound(target string) error {
	return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "daemon state directory is not registered", Fields: []diagnostic.Field{{Label: "requested state", Value: target}}, Hint: "run 'vm state list' to see registered state directories"}
}

func ambiguousStateTarget(target string, matches []RegisteredState) error {
	lines := make([]string, 0, len(matches))
	for _, match := range matches {
		lines = append(lines, fmt.Sprintf("%.12s  %s", match.ID, match.Directory))
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "daemon state directory reference is ambiguous",
		Fields: []diagnostic.Field{{Label: "requested state", Value: target}, {Label: "matches", Lines: lines}},
		Hint:   "use the complete path or a longer state ID prefix",
	}
}

func invalidRegistryDefault(path, directory string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "daemon state registry is invalid",
		Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "invalid default", Value: directory}},
		Hint:   "remove the registry and run one vm command for each required state directory",
	}
}

func (r *FileStateRegistry) path() (string, error) {
	if r.Path != "" {
		if !filepath.IsAbs(r.Path) {
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state registry path is unsafe", Fields: []diagnostic.Field{{Label: "received path", Value: r.Path}, {Label: "expected", Value: "an absolute path"}}}
		}
		return filepath.Clean(r.Path), nil
	}
	configDir := r.UserConfigDir
	if configDir == nil {
		configDir = os.UserConfigDir
	}
	base, err := configDir()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "daemon state registry path cannot be determined", Cause: err}
	}
	if !filepath.IsAbs(base) {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "daemon state registry path is unsafe", Fields: []diagnostic.Field{{Label: "received path", Value: base}, {Label: "expected", Value: "an absolute user configuration directory"}}}
	}
	return filepath.Join(base, "vm", "daemon-state-dirs.json"), nil
}

func registryAccessError(summary, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: cause}
}
