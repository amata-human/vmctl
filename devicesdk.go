// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package vmctl embeds the native device SDK so that vm can compile devices
// without a vmctl checkout or module download.
package vmctl

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
)

// ModulePath is the import path devices use for the SDK.
const ModulePath = "github.com/NVIDIA/vmctl"

// The device-only SDK: its public API and the runtime packages it links.
// TestDeviceSDKIsThePublicImportClosure keeps this list exact.
//
//go:embed go.mod
//go:embed pkg/device/*.go pkg/device/native/*.go pkg/device/firmware/*.go
//go:embed internal/diagnostic/*.go internal/deviceipc/*.go internal/devicefs/*.go
//go:embed internal/devicecore/*.go internal/devicecore/transport/*.go internal/devicecore/daemonclient/*.go
var deviceSDK embed.FS

// DeviceSDK is a standalone module containing only the SDK packages.
type DeviceSDK struct {
	// Files maps module-relative paths to contents, including go.mod.
	Files map[string][]byte
	// Packages lists the SDK's import paths.
	Packages []string
	// Hash identifies Files; it changes whenever any SDK source changes.
	Hash string
}

// EmbeddedDeviceSDK returns the SDK compiled into this vm binary.
var EmbeddedDeviceSDK = sync.OnceValues(func() (DeviceSDK, error) {
	sdk := DeviceSDK{Files: make(map[string][]byte)}
	packages := make(map[string]bool)
	err := fs.WalkDir(deviceSDK, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || name == "go.mod" || strings.HasSuffix(name, "_test.go") {
			return err
		}
		data, err := deviceSDK.ReadFile(name)
		if err != nil {
			return err
		}
		sdk.Files[name] = data
		packages[ModulePath+"/"+path.Dir(name)] = true
		return nil
	})
	if err != nil {
		return DeviceSDK{}, fmt.Errorf("read embedded device SDK: %w", err)
	}
	root, err := deviceSDK.ReadFile("go.mod")
	if err != nil {
		return DeviceSDK{}, fmt.Errorf("read embedded device SDK module: %w", err)
	}
	version := ""
	for _, line := range strings.Split(string(root), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "go "); ok {
			version = strings.TrimSpace(value)
		}
	}
	if version == "" {
		return DeviceSDK{}, fmt.Errorf("embedded device SDK module has no go version")
	}
	// The SDK has no third-party dependencies, so its module needs none.
	sdk.Files["go.mod"] = []byte("module " + ModulePath + "\n\ngo " + version + "\n")
	sdk.Packages = slices.Sorted(maps.Keys(packages))
	var content []byte
	for _, name := range slices.Sorted(maps.Keys(sdk.Files)) {
		content = fmt.Appendf(content, "%s\x00%d\x00", name, len(sdk.Files[name]))
		content = append(content, sdk.Files[name]...)
	}
	digest := sha256.Sum256(content)
	sdk.Hash = "sha256:" + hex.EncodeToString(digest[:])
	return sdk, nil
})
