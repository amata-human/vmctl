// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/google/go-containerregistry/pkg/authn"
)

type Credential struct {
	Username string `json:"username"`
	Secret   string `json:"secret"`
}

type credentialFile struct {
	Version    int                   `json:"version"`
	Registries map[string]Credential `json:"registries"`
}

type CredentialStore struct{ Path string }

func DefaultCredentialStore() (CredentialStore, error) {
	directory, err := os.UserConfigDir()
	if err != nil {
		return CredentialStore{}, fmt.Errorf("resolve user configuration directory: %w", err)
	}
	return CredentialStore{Path: filepath.Join(directory, "vm", "registry-auth.json")}, nil
}

func (s CredentialStore) Load(registry string) (Credential, bool, error) {
	contents, err := s.read()
	if err != nil {
		return Credential{}, false, err
	}
	credential, ok := contents.Registries[registry]
	return credential, ok, nil
}

func (s CredentialStore) Save(ctx context.Context, registry string, credential Credential) error {
	contents, err := s.read()
	if err != nil {
		return err
	}
	if contents.Registries == nil {
		contents.Registries = make(map[string]Credential)
	}
	contents.Version = 1
	contents.Registries[registry] = credential
	return action.Do(ctx, "publish registry credentials", func() error { return s.write(contents) })
}

func (s CredentialStore) Delete(ctx context.Context, registry string) (bool, error) {
	contents, err := s.read()
	if err != nil {
		return false, err
	}
	if _, ok := contents.Registries[registry]; !ok {
		return false, nil
	}
	delete(contents.Registries, registry)
	return true, action.Do(ctx, "publish registry credential removal", func() error { return s.write(contents) })
}

func (s CredentialStore) read() (credentialFile, error) {
	contents := credentialFile{Version: 1, Registries: make(map[string]Credential)}
	info, err := os.Lstat(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return contents, nil
	}
	if err != nil {
		return credentialFile{}, fmt.Errorf("inspect registry credential file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return credentialFile{}, fmt.Errorf("registry credential file must be a regular owner-only file")
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return credentialFile{}, fmt.Errorf("read registry credential file: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&contents); err != nil {
		return credentialFile{}, fmt.Errorf("decode registry credential file: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return credentialFile{}, fmt.Errorf("decode registry credential file: trailing JSON value")
	}
	if contents.Version != 1 || contents.Registries == nil {
		return credentialFile{}, fmt.Errorf("registry credential file has an unsupported format")
	}
	return contents, nil
}

func (s CredentialStore) write(contents credentialFile) (returnErr error) {
	directory := filepath.Dir(s.Path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create registry credential directory: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil { // #nosec G302 -- directories require execute permission and 0700 is owner-only
		return fmt.Errorf("secure registry credential directory: %w", err)
	}
	data, err := json.MarshalIndent(contents, "", "  ")
	if err != nil {
		return fmt.Errorf("encode registry credential file: %w", err)
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(directory, ".registry-auth-")
	if err != nil {
		return fmt.Errorf("create temporary registry credential file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() {
		if cleanupErr := os.Remove(temporaryPath); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, fmt.Errorf("remove temporary registry credential file: %w", cleanupErr))
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		primary := fmt.Errorf("secure temporary registry credential file: %w", err)
		return errors.Join(primary, temporary.Close())
	}
	writeErr := error(nil)
	if _, err := temporary.Write(data); err != nil {
		writeErr = err
	} else if err := temporary.Sync(); err != nil {
		writeErr = err
	}
	if err := temporary.Close(); writeErr == nil {
		writeErr = err
	}
	if writeErr != nil {
		return fmt.Errorf("write registry credential file: %w", writeErr)
	}
	if err := os.Rename(temporaryPath, s.Path); err != nil {
		return fmt.Errorf("publish registry credential file: %w", err)
	}
	directoryFile, err := os.Open(directory) // #nosec G304 -- directory is the parent of the configured credential store being durably synchronized
	if err != nil {
		return fmt.Errorf("open registry credential directory: %w", err)
	}
	syncErr := directoryFile.Sync()
	closeErr := directoryFile.Close()
	if syncErr != nil {
		return fmt.Errorf("sync registry credential directory: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close registry credential directory: %w", closeErr)
	}
	return nil
}

type StoreKeychain struct {
	Store    CredentialStore
	Fallback authn.Keychain
}

func (k StoreKeychain) Resolve(resource authn.Resource) (authn.Authenticator, error) {
	credential, ok, err := k.Store.Load(resource.RegistryStr())
	if err != nil {
		return nil, err
	}
	if ok {
		return authn.FromConfig(authn.AuthConfig{Username: credential.Username, Password: credential.Secret}), nil
	}
	if k.Fallback != nil {
		return k.Fallback.Resolve(resource)
	}
	return authn.Anonymous, nil
}
