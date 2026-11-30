// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package firmwarepackage manages immutable, reusable boot firmware packages.
package firmwarepackage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

type Registry interface {
	Push(context.Context, name.Reference, []firmwareartifact.Bundle, bool) (string, error)
	Pull(context.Context, name.Reference, firmwareartifact.Platform) (firmwareartifact.Bundle, error)
	List(context.Context, name.Repository) ([]firmwareartifact.Entry, error)
}

type Service struct {
	Store    *state.Store
	Registry Registry
	Platform firmwareartifact.Platform
}

func New(store *state.Store) (*Service, error) {
	credentials, err := ociregistry.DefaultCredentialStore()
	if err != nil {
		return nil, localError("firmware registry credentials cannot be located", "", err)
	}
	return &Service{Store: store, Platform: firmwareartifact.Platform{OS: "unknown", Architecture: runtime.GOARCH}, Registry: firmwareregistry.Client{Keychain: ociregistry.StoreKeychain{Store: credentials, Fallback: authn.DefaultKeychain}}}, nil
}

func localError(summary, path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: cause}
}

func (s *Service) root() string { return filepath.Join(s.Store.Dir(), "firmware-packages") }
func (s *Service) directory(digest string) string {
	return filepath.Join(s.root(), strings.TrimPrefix(digest, "sha256:"))
}

func (s *Service) lock(ctx context.Context) (func() error, error) {
	if s == nil || s.Store == nil {
		return nil, localError("firmware package storage is unavailable", "", nil)
	}
	release, err := s.Store.ClaimMachineOperation(ctx, "firmware-package-cache")
	if err != nil {
		return nil, err
	}
	if err := s.recover(); err != nil {
		return nil, errors.Join(err, release())
	}
	return release, nil
}

// Staging directory names are durable installation intents. The cache claim
// excludes active installers, so every stage found on entry is abandoned.
// Publication atomically renames a complete, fsynced stage to its content digest.
func (s *Service) recover() error {
	if err := os.MkdirAll(s.root(), 0700); err != nil {
		return localError("firmware package cache cannot be created", s.root(), err)
	}
	// The cache directory entry itself must survive a crash before anything
	// beneath it can be described as durably installed.
	if err := syncDir(s.Store.Dir()); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.root())
	if err != nil {
		return localError("firmware package cache cannot be read", s.root(), err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".install-") || strings.HasPrefix(entry.Name(), ".refs-") {
			path := filepath.Join(s.root(), entry.Name())
			if err := os.RemoveAll(path); err != nil {
				return localError("interrupted firmware package installation cannot be cleaned up", path, err)
			}
		}
	}
	return syncDir(s.root())
}

func syncDir(path string) error {
	f, err := os.Open(path) // #nosec G304 -- path is a managed state, cache, or private staging directory being durably synchronized
	if err != nil {
		return localError("firmware package directory cannot be opened", path, err)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return localError("firmware package directory cannot be synchronized", path, err)
	}
	return nil
}

func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- callers use fixed package filenames inside a newly created private cache staging directory
	if err != nil {
		return localError("firmware package file cannot be created", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return localError("firmware package file cannot be written", path, errors.Join(err, f.Close()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return localError("firmware package file cannot be synchronized", path, err)
	}
	return nil
}

func readFile(path string, maximum int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, localError("firmware package file cannot be inspected", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, firmwareartifact.Invalid("firmware package requires regular files within the supported size", nil)
	}
	f, err := os.Open(path) // #nosec G304 -- callers use fixed filenames in the managed cache or an explicitly selected local package directory
	if err != nil {
		return nil, localError("firmware package file cannot be opened", path, err)
	}
	b, readErr := io.ReadAll(io.LimitReader(f, maximum+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		return nil, localError("firmware package file cannot be read", path, err)
	}
	if int64(len(b)) > maximum {
		return nil, firmwareartifact.Invalid("firmware package file exceeds the supported size", nil)
	}
	return b, nil
}

func loadDirectory(path string) (firmwareartifact.Bundle, error) {
	config, err := readFile(filepath.Join(path, "package.json"), firmwareartifact.MaxConfigSize)
	if err != nil {
		return firmwareartifact.Bundle{}, err
	}
	m, err := firmwareartifact.Decode(config)
	if err != nil {
		return firmwareartifact.Bundle{}, err
	}
	firmware, err := readFile(filepath.Join(path, "firmware.bin"), firmwareartifact.MaxFirmwareSize)
	if err != nil {
		return firmwareartifact.Bundle{}, err
	}
	if err := firmwareartifact.ValidateFirmware(m, firmware); err != nil {
		return firmwareartifact.Bundle{}, err
	}
	return firmwareartifact.Bundle{Metadata: m, Config: config, Firmware: firmware}, nil
}

func (s *Service) load(digest string) (firmwareartifact.Bundle, error) {
	if !firmwareartifact.ValidDigest(digest) {
		return firmwareartifact.Bundle{}, firmwareartifact.Invalid("firmware package digest is invalid", nil)
	}
	directory := s.directory(digest)
	b, err := loadDirectory(directory)
	if err != nil {
		return b, err
	}
	manifest, err := readFile(filepath.Join(directory, "manifest.json"), firmwareartifact.MaxConfigSize)
	if err != nil {
		return b, err
	}
	return firmwareartifact.ValidateCached(b.Config, manifest, b.Firmware, digest)
}

func (s *Service) references() (map[string]string, error) {
	path := filepath.Join(s.root(), "references.json")
	data, err := readFile(path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]string), nil
	}
	if err != nil {
		return nil, err
	}
	var refs map[string]string
	if err := json.Unmarshal(data, &refs); err != nil {
		return nil, localError("firmware package references are invalid", path, err)
	}
	if refs == nil {
		return nil, firmwareartifact.Invalid("firmware package references are invalid", nil)
	}
	for _, digest := range refs {
		if !firmwareartifact.ValidDigest(digest) {
			return nil, firmwareartifact.Invalid("firmware package reference digest is invalid", nil)
		}
	}
	return refs, nil
}

func (s *Service) saveReferences(refs map[string]string) (returnErr error) {
	data, err := json.Marshal(refs)
	if err != nil {
		return localError("firmware package references cannot be encoded", s.root(), err)
	}
	f, err := os.CreateTemp(s.root(), ".refs-")
	if err != nil {
		return localError("firmware package references cannot be staged", s.root(), err)
	}
	path := f.Name()
	defer func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, localError("firmware package reference staging cannot be removed", path, err))
		}
	}()
	if _, err := f.Write(data); err != nil {
		return localError("firmware package references cannot be written", path, errors.Join(err, f.Close()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return localError("firmware package references cannot be synchronized", path, err)
	}
	if err := os.Rename(path, filepath.Join(s.root(), "references.json")); err != nil {
		return localError("firmware package references cannot be published", path, err)
	}
	return syncDir(s.root())
}

func (s *Service) Pull(ctx context.Context, ref name.Reference) (_ firmwareartifact.Entry, returnErr error) {
	release, err := s.lock(ctx)
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if s.Registry == nil {
		return firmwareartifact.Entry{}, localError("firmware registry is unavailable", "", nil)
	}
	b, err := s.Registry.Pull(ctx, ref, s.Platform)
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	if err := firmwareartifact.CheckPlatform(b.Metadata, s.Platform.OS, s.Platform.Architecture); err != nil {
		return firmwareartifact.Entry{}, err
	}
	if _, err := firmwareartifact.ValidateCached(b.Config, b.Manifest, b.Firmware, b.Digest); err != nil {
		return firmwareartifact.Entry{}, err
	}
	destination := s.directory(b.Digest)
	if _, err := os.Lstat(destination); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(s.root(), ".install-")
		if err != nil {
			return firmwareartifact.Entry{}, localError("firmware package installation cannot be staged", s.root(), err)
		}
		defer func() {
			if err := os.RemoveAll(stage); err != nil {
				returnErr = errors.Join(returnErr, localError("firmware package staging cannot be removed", stage, err))
			}
		}()
		if err := syncDir(s.root()); err != nil {
			return firmwareartifact.Entry{}, err
		}
		for _, item := range []struct {
			name string
			data []byte
		}{{"package.json", b.Config}, {"manifest.json", b.Manifest}, {"firmware.bin", b.Firmware}} {
			if err := writeFile(filepath.Join(stage, item.name), item.data); err != nil {
				return firmwareartifact.Entry{}, err
			}
		}
		if err := syncDir(stage); err != nil {
			return firmwareartifact.Entry{}, err
		}
		if err := ctx.Err(); err != nil {
			return firmwareartifact.Entry{}, localError("firmware package installation was canceled", destination, err)
		}
		if err := os.Rename(stage, destination); err != nil {
			return firmwareartifact.Entry{}, localError("firmware package installation cannot be published", destination, err)
		}
		if err := syncDir(s.root()); err != nil {
			return firmwareartifact.Entry{}, err
		}
	} else if err != nil {
		return firmwareartifact.Entry{}, localError("firmware package cache cannot be inspected", destination, err)
	} else if _, err := s.load(b.Digest); err != nil {
		return firmwareartifact.Entry{}, err
	}
	refs, err := s.references()
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	refs[s.Platform.Architecture+"\n"+ref.Name()] = b.Digest
	if err := s.saveReferences(refs); err != nil {
		return firmwareartifact.Entry{}, err
	}
	return firmwareartifact.Entry{Reference: ref.Name(), Digest: b.Digest, Metadata: b.Metadata, FirmwarePath: filepath.Join(destination, "firmware.bin")}, nil
}

func (s *Service) Resolve(ctx context.Context, target string) (_ firmwareartifact.Entry, returnErr error) {
	release, err := s.lock(ctx)
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	refs, err := s.references()
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	digest := target
	if !firmwareartifact.ValidDigest(target) {
		digest = refs[s.Platform.Architecture+"\n"+target]
	}
	if digest == "" {
		return firmwareartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "firmware package is not available locally", Fields: []diagnostic.Field{{Label: "reference", Value: target}}, Hint: "run 'vm firmware pull' for this reference", Cause: identifier.ErrNotFound}
	}
	b, err := s.load(digest)
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	if err := firmwareartifact.CheckPlatform(b.Metadata, s.Platform.OS, s.Platform.Architecture); err != nil {
		return firmwareartifact.Entry{}, err
	}
	return firmwareartifact.Entry{Reference: target, Digest: digest, Metadata: b.Metadata, FirmwarePath: filepath.Join(s.directory(digest), "firmware.bin")}, nil
}

func (s *Service) List(ctx context.Context) (_ []firmwareartifact.Entry, returnErr error) {
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	refs, err := s.references()
	if err != nil {
		return nil, err
	}
	directories, err := os.ReadDir(s.root())
	if err != nil {
		return nil, localError("firmware package cache cannot be read", s.root(), err)
	}
	entries := make([]firmwareartifact.Entry, 0)
	for _, directory := range directories {
		digest := "sha256:" + directory.Name()
		if !directory.IsDir() || !firmwareartifact.ValidDigest(digest) {
			continue
		}
		b, err := s.load(digest)
		if err != nil {
			return nil, err
		}
		var references []string
		for ref, d := range refs {
			if d == digest {
				_, reference, found := strings.Cut(ref, "\n")
				if !found {
					return nil, firmwareartifact.Invalid("firmware package reference architecture is missing", nil)
				}
				references = append(references, reference)
			}
		}
		sort.Strings(references)
		if len(references) == 0 {
			references = []string{""}
		}
		for _, ref := range references {
			entries = append(entries, firmwareartifact.Entry{Reference: ref, Digest: digest, Metadata: b.Metadata})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Metadata.Name != b.Metadata.Name {
			return a.Metadata.Name < b.Metadata.Name
		}
		if a.Metadata.Version != b.Metadata.Version {
			return a.Metadata.Version < b.Metadata.Version
		}
		if a.Reference != b.Reference {
			return a.Reference < b.Reference
		}
		return a.Digest < b.Digest
	})
	return entries, nil
}

func (s *Service) ListRemote(ctx context.Context, repository name.Repository) ([]firmwareartifact.Entry, error) {
	if s.Registry == nil {
		return nil, localError("firmware registry is unavailable", "", nil)
	}
	return s.Registry.List(ctx, repository)
}

func (s *Service) Push(ctx context.Context, source string, ref name.Reference, replace bool) (_ string, returnErr error) {
	if s.Registry == nil {
		return "", localError("firmware registry is unavailable", "", nil)
	}
	var bundles []firmwareartifact.Bundle
	if firmwareartifact.ValidDigest(source) {
		release, err := s.lock(ctx)
		if err != nil {
			return "", err
		}
		defer func() { returnErr = errors.Join(returnErr, release()) }()
		b, err := s.load(source)
		if err != nil {
			return "", err
		}
		bundles = append(bundles, b)
	} else {
		if _, err := os.Lstat(filepath.Join(source, "package.json")); err == nil {
			b, err := loadDirectory(source)
			if err != nil {
				return "", err
			}
			bundles = append(bundles, b)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", localError("firmware package source cannot be inspected", source, err)
		} else {
			children, err := os.ReadDir(source)
			if err != nil {
				return "", localError("firmware package directory cannot be read", source, err)
			}
			for _, child := range children {
				if !child.IsDir() {
					return "", firmwareartifact.Invalid("firmware release directory must contain only platform directories", nil)
				}
				b, err := loadDirectory(filepath.Join(source, child.Name()))
				if err != nil {
					return "", err
				}
				bundles = append(bundles, b)
			}
		}
	}
	return s.Registry.Push(ctx, ref, bundles, replace)
}
