// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package devicepackage manages immutable, reusable native device packages.
package devicepackage

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl"
	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/gotoolchain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

type Registry interface {
	Push(context.Context, name.Reference, []deviceartifact.Bundle, bool) (string, error)
	Pull(context.Context, name.Reference, deviceartifact.Platform) (deviceartifact.Bundle, error)
	List(context.Context, name.Repository) ([]deviceartifact.Entry, error)
}

// Compiler turns a device's Go main package into a shared library and the
// interface its registered setup declares.
type Compiler interface {
	Build(ctx context.Context, module godevice.Module, library string) error
	Describe(ctx context.Context, module godevice.Module) ([]byte, error)
	Toolchain(ctx context.Context, source string) (map[string]string, error)
}

type Service struct {
	Compression compress.Settings
	Store       *state.Store
	Registry    Registry
	Compiler    Compiler
	Platform    deviceartifact.Platform
}

func New(store *state.Store, settings ...compress.Settings) (*Service, error) {
	compression := compress.Default()
	if len(settings) > 0 {
		compression = settings[0]
	}
	credentials, err := ociregistry.DefaultCredentialStore()
	if err != nil {
		return nil, localError("device registry credentials cannot be located", "", err)
	}
	minimum, err := deviceSDKGoVersion()
	if err != nil {
		return nil, err
	}
	return &Service{Compression: compression, Store: store, Platform: HostPlatform(), Compiler: godevice.Compiler{Resolve: gotoolchain.Resolve, Minimum: minimum}, Registry: deviceregistry.Client{Compression: compression, Keychain: ociregistry.StoreKeychain{Store: credentials, Fallback: authn.DefaultKeychain}}}, nil
}

// deviceSDKGoVersion is the go directive of the embedded device SDK, the oldest
// Go that can build a device against it.
func deviceSDKGoVersion() (string, error) {
	sdk, err := vmctl.EmbeddedDeviceSDK()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "embedded device SDK is unavailable", Cause: err}
	}
	for _, line := range strings.Split(string(sdk.Files["go.mod"]), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "go "); ok {
			return strings.TrimSpace(value), nil
		}
	}
	return "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "embedded device SDK declares no go version"}
}

// HostPlatform is the portable package baseline for this host's CPU architecture.
func HostPlatform() deviceartifact.Platform {
	variant := "v1"
	if runtime.GOARCH == "arm64" {
		variant = "v8"
	}
	return deviceartifact.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH, Variant: variant}
}

func localError(summary, path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: cause}
}

func (s *Service) root() string { return filepath.Join(s.Store.Dir(), "device-packages") }
func (s *Service) directory(digest string) string {
	return filepath.Join(s.root(), strings.TrimPrefix(digest, "sha256:"))
}

func (s *Service) lock(ctx context.Context) (func() error, error) {
	if s == nil || s.Store == nil {
		return nil, localError("device package storage is unavailable", "", nil)
	}
	release, err := s.Store.ClaimMachineOperation(ctx, "device-package-cache")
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
		return localError("device package cache cannot be created", s.root(), err)
	}
	// The cache directory entry itself must survive a crash before anything
	// beneath it can be described as durably installed.
	if err := syncDir(s.Store.Dir()); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.root())
	if err != nil {
		return localError("device package cache cannot be read", s.root(), err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".install-") || strings.HasPrefix(entry.Name(), ".refs-") {
			path := filepath.Join(s.root(), entry.Name())
			if err := os.RemoveAll(path); err != nil {
				return localError("interrupted device package installation cannot be cleaned up", path, err)
			}
		}
	}
	return syncDir(s.root())
}

func syncDir(path string) error {
	f, err := os.Open(path) // #nosec G304 -- path is a managed state, cache, or private staging directory being durably synchronized
	if err != nil {
		return localError("device package directory cannot be opened", path, err)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return localError("device package directory cannot be synchronized", path, err)
	}
	return nil
}

func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- callers use fixed package filenames inside a newly created private cache staging directory
	if err != nil {
		return localError("device package file cannot be created", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return localError("device package file cannot be written", path, errors.Join(err, f.Close()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return localError("device package file cannot be synchronized", path, err)
	}
	return nil
}

func readFile(path string, maximum int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, localError("device package file cannot be inspected", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, deviceartifact.Invalid("device package requires regular files within the supported size", nil)
	}
	f, err := os.Open(path) // #nosec G304 -- callers use fixed filenames in the managed cache or an explicitly selected local package directory
	if err != nil {
		return nil, localError("device package file cannot be opened", path, err)
	}
	b, readErr := io.ReadAll(io.LimitReader(f, maximum+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		return nil, localError("device package file cannot be read", path, err)
	}
	if int64(len(b)) > maximum {
		return nil, deviceartifact.Invalid("device package file exceeds the supported size", nil)
	}
	return b, nil
}

func loadDirectory(path string) (deviceartifact.Bundle, error) {
	config, err := readFile(filepath.Join(path, "package.json"), deviceartifact.MaxConfigSize)
	if err != nil {
		return deviceartifact.Bundle{}, err
	}
	m, err := deviceartifact.Decode(config)
	if err != nil {
		return deviceartifact.Bundle{}, err
	}
	library, err := readFile(filepath.Join(path, "device.so"), deviceartifact.MaxLibrarySize)
	if err != nil {
		return deviceartifact.Bundle{}, err
	}
	if err := deviceartifact.ValidateLibrary(m, library); err != nil {
		return deviceartifact.Bundle{}, err
	}
	return deviceartifact.Bundle{Metadata: m, Config: config, Library: library}, nil
}

func (s *Service) load(digest string) (deviceartifact.Bundle, error) {
	if !deviceartifact.ValidDigest(digest) {
		return deviceartifact.Bundle{}, deviceartifact.Invalid("device package digest is invalid", nil)
	}
	directory := s.directory(digest)
	b, err := loadDirectory(directory)
	if err != nil {
		return b, err
	}
	manifest, err := readFile(filepath.Join(directory, "manifest.json"), deviceartifact.MaxConfigSize)
	if err != nil {
		return b, err
	}
	return deviceartifact.ValidateCached(b.Config, manifest, b.Library, digest)
}

func (s *Service) references() (map[string]string, error) {
	return s.index("references.json", "device package references")
}

func (s *Service) saveReferences(refs map[string]string) error {
	return s.saveIndex("references.json", "device package references", refs)
}

// index reads a small digest-valued map published atomically in the cache.
func (s *Service) index(file, subject string) (map[string]string, error) {
	path := filepath.Join(s.root(), file)
	data, err := readFile(path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]string), nil
	}
	if err != nil {
		return nil, err
	}
	var entries map[string]string
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, localError(subject+" are invalid", path, err)
	}
	if entries == nil {
		return nil, deviceartifact.Invalid(subject+" are invalid", nil)
	}
	for _, digest := range entries {
		if !deviceartifact.ValidDigest(digest) {
			return nil, deviceartifact.Invalid(subject+" contain an invalid digest", nil)
		}
	}
	return entries, nil
}

func (s *Service) saveIndex(file, subject string, entries map[string]string) (returnErr error) {
	data, err := json.Marshal(entries)
	if err != nil {
		return localError(subject+" cannot be encoded", s.root(), err)
	}
	f, err := os.CreateTemp(s.root(), ".refs-")
	if err != nil {
		return localError(subject+" cannot be staged", s.root(), err)
	}
	path := f.Name()
	defer func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, localError(subject+" staging cannot be removed", path, err))
		}
	}()
	if _, err := f.Write(data); err != nil {
		return localError(subject+" cannot be written", path, errors.Join(err, f.Close()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return localError(subject+" cannot be synchronized", path, err)
	}
	if err := os.Rename(path, filepath.Join(s.root(), file)); err != nil {
		return localError(subject+" cannot be published", path, err)
	}
	return syncDir(s.root())
}

func (s *Service) Pull(ctx context.Context, ref name.Reference) (_ deviceartifact.Entry, returnErr error) {
	release, err := s.lock(ctx)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if s.Registry == nil {
		return deviceartifact.Entry{}, localError("device registry is unavailable", "", nil)
	}
	b, err := s.Registry.Pull(ctx, ref, s.Platform)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	if err := deviceartifact.CheckHost(b.Metadata, s.Platform.OS, s.Platform.Architecture); err != nil {
		return deviceartifact.Entry{}, err
	}
	if _, err := deviceartifact.ValidateCached(b.Config, b.Manifest, b.Library, b.Digest); err != nil {
		return deviceartifact.Entry{}, err
	}
	if err := s.install(ctx, b); err != nil {
		return deviceartifact.Entry{}, err
	}
	refs, err := s.references()
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	refs[ref.Name()] = b.Digest
	if err := s.saveReferences(refs); err != nil {
		return deviceartifact.Entry{}, err
	}
	return deviceartifact.Entry{Reference: ref.Name(), Digest: b.Digest, Metadata: b.Metadata, LibraryPath: filepath.Join(s.directory(b.Digest), "device.so")}, nil
}

// install publishes a verified bundle under its manifest digest. The caller
// holds the cache claim. Existing content is revalidated rather than replaced.
func (s *Service) install(ctx context.Context, b deviceartifact.Bundle) (returnErr error) {
	destination := s.directory(b.Digest)
	if _, err := os.Lstat(destination); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(s.root(), ".install-")
		if err != nil {
			return localError("device package installation cannot be staged", s.root(), err)
		}
		defer func() {
			if err := os.RemoveAll(stage); err != nil {
				returnErr = errors.Join(returnErr, localError("device package staging cannot be removed", stage, err))
			}
		}()
		if err := syncDir(s.root()); err != nil {
			return err
		}
		for _, item := range []struct {
			name string
			data []byte
		}{{"package.json", b.Config}, {"manifest.json", b.Manifest}, {"device.so", b.Library}} {
			if err := writeFile(filepath.Join(stage, item.name), item.data); err != nil {
				return err
			}
		}
		if err := syncDir(stage); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return localError("device package installation was canceled", destination, err)
		}
		if err := os.Rename(stage, destination); err != nil {
			return localError("device package installation cannot be published", destination, err)
		}
		if err := syncDir(s.root()); err != nil {
			return err
		}
	} else if err != nil {
		return localError("device package cache cannot be inspected", destination, err)
	} else if _, err := s.load(b.Digest); err != nil {
		return err
	}
	return nil
}

func (s *Service) Resolve(ctx context.Context, target string) (_ deviceartifact.Entry, returnErr error) {
	release, err := s.lock(ctx)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	refs, err := s.references()
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	digest := target
	if !deviceartifact.ValidDigest(target) {
		digest = refs[target]
	}
	if digest == "" {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "device package is not available locally", Fields: []diagnostic.Field{{Label: "reference", Value: target}}, Hint: "run 'vm devices pull' for this reference", Cause: identifier.ErrNotFound}
	}
	b, err := s.load(digest)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	if err := deviceartifact.CheckHost(b.Metadata, s.Platform.OS, s.Platform.Architecture); err != nil {
		return deviceartifact.Entry{}, err
	}
	return deviceartifact.Entry{Reference: target, Digest: digest, Metadata: b.Metadata, LibraryPath: filepath.Join(s.directory(digest), "device.so")}, nil
}

func (s *Service) List(ctx context.Context) (_ []deviceartifact.Entry, returnErr error) {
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
		return nil, localError("device package cache cannot be read", s.root(), err)
	}
	entries := make([]deviceartifact.Entry, 0)
	for _, directory := range directories {
		digest := "sha256:" + directory.Name()
		if !directory.IsDir() || !deviceartifact.ValidDigest(digest) {
			continue
		}
		b, err := s.load(digest)
		if err != nil {
			return nil, err
		}
		var references []string
		for ref, d := range refs {
			if d == digest {
				references = append(references, ref)
			}
		}
		sort.Strings(references)
		if len(references) == 0 {
			references = []string{""}
		}
		for _, ref := range references {
			entries = append(entries, deviceartifact.Entry{Reference: ref, Digest: digest, Metadata: b.Metadata})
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

func (s *Service) ListRemote(ctx context.Context, repository name.Repository) ([]deviceartifact.Entry, error) {
	if s.Registry == nil {
		return nil, localError("device registry is unavailable", "", nil)
	}
	return s.Registry.List(ctx, repository)
}

func (s *Service) Push(ctx context.Context, source string, ref name.Reference, replace bool) (_ string, returnErr error) {
	if s.Registry == nil {
		return "", localError("device registry is unavailable", "", nil)
	}
	var bundles []deviceartifact.Bundle
	if deviceartifact.ValidDigest(source) {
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
			return "", localError("device package source cannot be inspected", source, err)
		} else {
			children, err := os.ReadDir(source)
			if err != nil {
				return "", localError("device package directory cannot be read", source, err)
			}
			for _, child := range children {
				if !child.IsDir() {
					return "", deviceartifact.Invalid("device release directory must contain only platform directories", nil)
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
