// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicepackage

import (
	"bytes"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl"
	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/google/go-containerregistry/pkg/name"
)

// DevelopmentVersion identifies packages built without an explicit release version.
const DevelopmentVersion = "0.0.0-dev"

// BuildRequest selects a device's Go main package. Reference optionally
// records a local tag; Version defaults to DevelopmentVersion.
type BuildRequest struct {
	Source    string
	Reference name.Reference
	Version   string
}

// Build compiles a host-platform package and installs it in the local cache.
// Its interface comes from the device's registered setup, never from files in
// the source tree. The device compiles against the SDK embedded in vm, so no
// vmctl checkout or download is needed. Like image builds, a build is keyed by
// a hash of its directory, here the device's whole Go module, with the SDK
// supplied as an additional hash: unchanged inputs reuse the cached package.
func (s *Service) Build(ctx context.Context, request BuildRequest) (_ deviceartifact.Entry, returnErr error) {
	if s == nil || s.Compiler == nil {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device compiler is unavailable"}
	}
	info, err := os.Stat(request.Source)
	if err != nil || !info.IsDir() {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device build source is not a directory",
			Fields: []diagnostic.Field{{Label: "expected path", Value: request.Source}}, Hint: "select the device's Go main package directory", Cause: err}
	}
	version := request.Version
	if version == "" {
		version = DevelopmentVersion
	}
	root, err := moduleRoot(request.Source)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	sdk, sdkHash, err := s.deviceSDK(ctx)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	key, err := s.inputHash(ctx, request.Source, root, version, sdkHash)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	if entry, found, err := s.cachedBuild(ctx, key, request.Reference); err != nil || found {
		return entry, err
	}
	workspace, err := os.MkdirTemp("", "vm-device-build-")
	if err != nil {
		return deviceartifact.Entry{}, localError("device build workspace cannot be created", os.TempDir(), err)
	}
	defer func() {
		if err := os.RemoveAll(workspace); err != nil {
			returnErr = errors.Join(returnErr, localError("device build workspace cannot be removed", workspace, err))
		}
	}()
	// Build a private copy beside the SDK. The copy may be edited, its key
	// describes exactly what is compiled, and the library records only the
	// relative SDK path.
	module, err := stageModule(root, request.Source, sdk, workspace)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	built, err := s.inputHash(ctx, module.Source, module.Root, version, sdkHash)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	generated, err := s.Compiler.Describe(ctx, module)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	descriptor, err := deviceartifact.DecodeDescriptor(generated)
	if err != nil {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native device declares an invalid interface",
			Fields: []diagnostic.Field{{Label: "source directory", Value: request.Source}}, Hint: "fix the device's setup declarations", Cause: err}
	}
	path := filepath.Join(workspace, "device.so")
	if err := s.Compiler.Build(ctx, module, path); err != nil {
		return deviceartifact.Entry{}, err
	}
	library, err := readFile(path, deviceartifact.MaxLibrarySize)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	libc, err := deviceartifact.MinimumGlibc(library)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	if descriptor.HasUSBEndpoint() && !hasEndpointSymbols(library, "VMDeviceOpenUSB1", "VMDeviceCloseUSB1") {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device declares a USB endpoint but its library lacks USB endpoint ABI 1"}
	}
	if descriptor.HasI2CTarget() && !hasEndpointSymbols(library, "VMDeviceI2CTransfer1", "VMDeviceOpen", "VMDeviceClose", "VMDeviceReset") {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device declares an I2C target but its library lacks I2C target ABI 1"}
	}
	architectures := []string{"x86_64", "aarch64"}
	machines := []string{"q35", "virt"}
	if descriptor.HasUSBEndpoint() || descriptor.HasI2CTarget() {
		machines = append(machines, "ast2600-evb")
	}
	if descriptor.OnlyI2CTargets() {
		architectures = []string{"aarch64"}
		machines = []string{"ast2600-evb"}
	}
	b, err := deviceregistry.Encode(deviceartifact.Bundle{Library: library, Metadata: deviceartifact.Metadata{
		Schema: deviceartifact.Schema, Name: descriptor.Name, Version: version, Platform: s.Platform,
		Runtime:            deviceartifact.Runtime{NativeABI: 2, Frontend: deviceartifact.NativeFrontend(descriptor), QEMU: []string{native.QEMUVersion}},
		Libc:               deviceartifact.Libc{Name: "glibc", MinimumVersion: libc},
		GuestArchitectures: architectures, GuestMachines: machines,
		Device:  descriptor,
		Library: deviceartifact.Library{Digest: deviceartifact.Digest(library), Size: int64(len(library))},
	}}, s.Compression)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	release, err := s.lock(ctx)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if err := s.install(ctx, b); err != nil {
		return deviceartifact.Entry{}, err
	}
	builds, err := s.index(buildsFile, buildsSubject)
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	builds[built] = b.Digest
	if err := s.saveIndex(buildsFile, buildsSubject, builds); err != nil {
		return deviceartifact.Entry{}, err
	}
	return s.entry(b.Digest, b.Metadata, request.Reference)
}

const (
	buildsFile    = "builds.json"
	buildsSubject = "device build cache entries"
	// builderVersion changes whenever vmctl derives package metadata differently.
	builderVersion = "vm.device/build/v2"
)

// cachedBuild returns the package previously built from identical inputs.
func (s *Service) cachedBuild(ctx context.Context, key string, ref name.Reference) (_ deviceartifact.Entry, _ bool, returnErr error) {
	release, err := s.lock(ctx)
	if err != nil {
		return deviceartifact.Entry{}, false, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	builds, err := s.index(buildsFile, buildsSubject)
	if err != nil {
		return deviceartifact.Entry{}, false, err
	}
	digest, found := builds[key]
	if !found {
		return deviceartifact.Entry{}, false, nil
	}
	b, err := s.load(digest)
	if errors.Is(err, os.ErrNotExist) {
		return deviceartifact.Entry{}, false, nil
	}
	if err != nil {
		return deviceartifact.Entry{}, false, err
	}
	entry, err := s.entry(digest, b.Metadata, ref)
	return entry, err == nil, err
}

// entry describes an installed package and optionally tags it. The caller
// holds the cache claim.
func (s *Service) entry(digest string, metadata deviceartifact.Metadata, ref name.Reference) (deviceartifact.Entry, error) {
	entry := deviceartifact.Entry{Digest: digest, Metadata: metadata, LibraryPath: filepath.Join(s.directory(digest), "device.so")}
	if ref == nil {
		return entry, nil
	}
	refs, err := s.references()
	if err != nil {
		return deviceartifact.Entry{}, err
	}
	refs[ref.Name()] = digest
	if err := s.saveReferences(refs); err != nil {
		return deviceartifact.Entry{}, err
	}
	entry.Reference = ref.Name()
	return entry, nil
}

func (s *Service) inputHash(ctx context.Context, source, root, version, sdkHash string) (string, error) {
	toolchain, err := s.Compiler.Toolchain(ctx, source)
	if err != nil {
		return "", err
	}
	// One module may contain several devices; the main package selects one.
	main, err := filepath.Rel(root, source)
	if err != nil {
		return "", localError("device source is outside its module", source, err)
	}
	arguments := map[string]string{
		"device:package": filepath.ToSlash(main),
		"device:builder": builderVersion, "device:version": version, "device:qemu": native.QEMUVersion,
		"device:platform": s.Platform.OS + "/" + s.Platform.Architecture + "/" + s.Platform.Variant,
	}
	for name, value := range toolchain {
		arguments["go:"+name] = value
	}
	metadata, err := buildinput.Calculate(ctx, buildinput.Request{
		Sources:   []buildinput.Source{{Kind: "device", Root: root, Path: root, ExcludeDirectories: []string{".git"}}},
		Arguments: arguments, AdditionalHash: sdkHash,
	})
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native device build inputs cannot be hashed",
			Fields: []diagnostic.Field{{Label: "module directory", Value: root}}, Hint: "replace symbolic links or special files in the device module", Cause: err}
	}
	return metadata.Hash, nil
}

// stageModule copies the device module into workspace/device, without VCS
// metadata, and links the SDK at workspace/sdk. Both trees are accessed
// through os.Root, so the copy cannot follow links out of the module.
func stageModule(root, source, sdk, workspace string) (_ godevice.Module, returnErr error) {
	relative, err := filepath.Rel(root, source)
	if err != nil {
		return godevice.Module{}, localError("device source is outside its module", source, err)
	}
	copyRoot := filepath.Join(workspace, "device")
	failure := func(err error) error {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device module cannot be copied for building",
			Fields: []diagnostic.Field{{Label: "module directory", Value: root}}, Hint: "replace symbolic links or special files in the device module", Cause: err}
	}
	if err := os.Mkdir(copyRoot, 0700); err != nil {
		return godevice.Module{}, failure(err)
	}
	from, err := os.OpenRoot(root)
	if err != nil {
		return godevice.Module{}, failure(err)
	}
	defer func() { returnErr = errors.Join(returnErr, from.Close()) }()
	to, err := os.OpenRoot(copyRoot)
	if err != nil {
		return godevice.Module{}, failure(err)
	}
	defer func() { returnErr = errors.Join(returnErr, to.Close()) }()
	err = fs.WalkDir(from.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		switch {
		case walkErr != nil:
			return walkErr
		case entry.IsDir() && entry.Name() == ".git" && name != ".":
			return fs.SkipDir
		case entry.IsDir() && name == ".":
			return nil
		case entry.IsDir():
			return to.Mkdir(name, 0700)
		case !entry.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", name)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := from.ReadFile(name)
		if err != nil {
			return err
		}
		return to.WriteFile(name, data, info.Mode().Perm()|0600)
	})
	if err != nil {
		return godevice.Module{}, failure(err)
	}
	if err := os.Symlink(sdk, filepath.Join(workspace, "sdk")); err != nil {
		return godevice.Module{}, localError("device SDK cannot be linked for building", workspace, err)
	}
	return godevice.Module{Source: filepath.Join(copyRoot, relative), Root: copyRoot, SDK: "../sdk"}, nil
}

// moduleRoot finds the device's own Go module: the nearest go.mod at or above
// source. The module is the device's build directory for change detection.
func moduleRoot(source string) (string, error) {
	for directory := source; ; directory = filepath.Dir(directory) {
		data, err := os.ReadFile(filepath.Join(directory, "go.mod")) // #nosec G304 -- manifest of the selected device source
		if err == nil {
			if modulePath(data) == vmctl.ModulePath {
				return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device must be its own Go module",
					Fields: []diagnostic.Field{{Label: "source directory", Value: source}, {Label: "module", Value: vmctl.ModulePath}},
					Hint:   "add a go.mod for the device, for example with 'go mod init'; devices compile against vm's embedded SDK"}
			}
			return directory, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", localError("device module cannot be read", filepath.Join(directory, "go.mod"), err)
		}
		if filepath.Dir(directory) == directory {
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device build source is not in a Go module",
				Fields: []diagnostic.Field{{Label: "source directory", Value: source}}, Hint: "run 'go mod init' in the device directory"}
		}
	}
}

func modulePath(goMod []byte) string {
	for _, line := range strings.Split(string(goMod), "\n") {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.Trim(strings.TrimSpace(path), `"`)
		}
	}
	return ""
}

// deviceSDK materializes vm's embedded SDK once per SDK hash, beneath the
// package cache, and returns its directory and hash.
func (s *Service) deviceSDK(ctx context.Context) (_ string, _ string, returnErr error) {
	sdk, err := vmctl.EmbeddedDeviceSDK()
	if err != nil {
		return "", "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "embedded device SDK is unavailable", Cause: err}
	}
	release, err := s.lock(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	parent := filepath.Join(s.root(), "sdk")
	destination := filepath.Join(parent, strings.TrimPrefix(sdk.Hash, "sha256:"))
	if _, err := os.Lstat(destination); err == nil {
		return destination, sdk.Hash, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", "", localError("device SDK cannot be inspected", destination, err)
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", "", localError("device SDK directory cannot be created", parent, err)
	}
	// Staging names are removed by recover if extraction is interrupted.
	stage, err := os.MkdirTemp(s.root(), ".install-")
	if err != nil {
		return "", "", localError("device SDK cannot be staged", s.root(), err)
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			returnErr = errors.Join(returnErr, localError("device SDK staging cannot be removed", stage, err))
		}
	}()
	for name, data := range sdk.Files {
		path := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return "", "", localError("device SDK cannot be written", path, err)
		}
		if err := writeFile(path, data); err != nil {
			return "", "", err
		}
	}
	if err := os.Rename(stage, destination); err != nil {
		return "", "", localError("device SDK cannot be published", destination, err)
	}
	return destination, sdk.Hash, syncDir(parent)
}

func hasEndpointSymbols(library []byte, required ...string) bool {
	f, err := elf.NewFile(bytes.NewReader(library))
	if err != nil {
		return false
	}
	symbols, err := f.DynamicSymbols()
	if err != nil {
		return false
	}
	missing := make(map[string]bool, len(required))
	for _, name := range required {
		missing[name] = true
	}
	for _, symbol := range symbols {
		if symbol.Section != elf.SHN_UNDEF && elf.ST_TYPE(symbol.Info) == elf.STT_FUNC {
			delete(missing, symbol.Name)
		}
	}
	return len(missing) == 0
}
