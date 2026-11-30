// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// Device keeps shared storage once per logical device. Execution state belongs
// to each attachment's QEMU stream. Policies are private launch credentials and
// are included only in the owner-only checkpoint, never inspection output.
type Device struct {
	Directories []string                    `json:"directories,omitempty"`
	Spec        domain.VirtualDevice        `json:"spec"`
	Policies    map[string]transport.Config `json:"policies"`
	Files       map[string]File             `json:"files"`
}

func (s Service) collectDevices(ctx context.Context, b *Bundle) error {
	all, err := s.Store.ListDevices(ctx)
	if err != nil {
		return err
	}
	members := map[string]bool{}
	for _, m := range b.Machines {
		members[m.Spec.ID] = true
	}
	b.Devices = map[string]Device{}
	for _, d := range all {
		if d.Stack != b.Stack.Name {
			continue
		}
		if d.Phase != "ready" || d.LifecycleEpoch == "" {
			return failure("checkpoint device lifecycle authority is unavailable", fmt.Errorf("device %s: repair legacy checkpoint metadata before retrying", d.Name))
		}
		if !validName(deviceChunkName(b.Stack.Name, d.Name)) {
			return failure("checkpoint device name is invalid", fmt.Errorf("device %s", d.Name))
		}
		if _, err := s.resolveDevicePackage(ctx, d); err != nil {
			return err
		}
		d.Library = ""
		chunk := Device{Spec: d, Policies: map[string]transport.Config{}, Files: map[string]File{}}
		bindings := map[string]bool{}
		for _, p := range d.Ports {
			bindings[p.BindingID] = true
		}
		for _, p := range d.Ports {
			if p.Policy.PeerID != "" && !bindings[p.Policy.PeerID] {
				return failure("checkpoint does not support external device peers", fmt.Errorf("device %s, port %s", d.Name, p.Name))
			}
			if p.Offer != "" || (p.MachineID != "" && !members[p.MachineID]) {
				return failure("checkpoint requires stack-local device attachments", fmt.Errorf("device %s, port %s", d.Name, p.Name))
			}
			chunk.Policies[p.Name] = p.Policy
		}
		b.Devices[deviceChunkName(b.Stack.Name, d.Name)] = chunk
	}
	for _, m := range b.Machines {
		for _, a := range m.Spec.Devices {
			d, ok := b.Devices[deviceChunkName(b.Stack.Name, a.Source)]
			if !ok || d.Spec.ID != a.DeviceID {
				return failure("checkpoint device ownership is invalid", fmt.Errorf("machine %s, device %s", m.Spec.Name, a.Name))
			}
		}
	}
	return nil
}

func (s Service) captureDevices(ctx context.Context, b *Bundle, staging string, machines []domain.Machine) error {
	for _, m := range machines {
		if len(m.Devices) == 0 {
			continue
		}
		runtime, ok := s.Runtime.(interface {
			FreezeDevices(context.Context, domain.Machine) error
		})
		if !ok {
			return failure("native device freeze is unavailable", nil)
		}
		if err := runtime.FreezeDevices(ctx, m); err != nil {
			return err
		}
	}
	for name, chunk := range b.Devices {
		base := filepath.Join(b.Stack.Name, ".devices", name)
		dir := filepath.Join(staging, base)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		add := func(key, source string) error {
			target := filepath.Join(dir, key)
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			if err := copyFile(ctx, source, target); err != nil {
				return err
			}
			f, err := describeFile(ctx, staging, filepath.Join(base, key))
			if err != nil {
				return err
			}
			chunk.Files[key] = f
			return nil
		}
		source := filepath.Join(s.Store.Dir(), "devices", chunk.Spec.ID, "files")
		if chunk.Spec.Descriptor.Filesystem {
			if err := filepath.WalkDir(source, func(path string, e fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if e.Type()&os.ModeSymlink != 0 {
					return failure("device checkpoint does not support symlinks", fmt.Errorf("device %s", name))
				}
				rel, err := filepath.Rel(source, path)
				if err != nil {
					return err
				}
				if e.IsDir() {
					chunk.Directories = append(chunk.Directories, filepath.Join("files", rel))
					return os.MkdirAll(filepath.Join(dir, "files", rel), 0700)
				}
				return add(filepath.Join("files", rel), path)
			}); err != nil {
				return err
			}
		}
		if err := syncDir(dir); err != nil {
			return err
		}
		b.Devices[name] = chunk
	}
	return nil
}

func validateDeviceChunks(b Bundle, check func(File) error) error {
	ids := map[string]bool{}
	for name, d := range b.Devices {
		if !validName(name) || name != deviceChunkName(b.Stack.Name, d.Spec.Name) || !validName(d.Spec.ID) || ids[d.Spec.ID] || d.Spec.Stack != b.Stack.Name {
			return failure("bundle device identity is invalid", nil)
		}
		ids[d.Spec.ID] = true
		if _, ok := d.Files["library.so"]; ok {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "snapshot contains an embedded device library", Fields: []diagnostic.Field{{Label: "device", Value: d.Spec.Name}}, Hint: "capture a new snapshot that references the device package"}
		}
		if !deviceartifact.ValidDigest(d.Spec.ImageDigest) || d.Spec.Library != "" {
			return failure("bundle device package reference is invalid", fmt.Errorf("device %s", d.Spec.Name))
		}
		for _, directory := range d.Directories {
			if directory != "files" && (filepath.Clean(directory) != directory || !filepath.IsLocal(directory) || !strings.HasPrefix(directory, "files/")) {
				return failure("bundle device directory path is invalid", nil)
			}
		}
		for key, file := range d.Files {
			if filepath.Clean(key) != key || !filepath.IsLocal(key) || !strings.HasPrefix(key, "files/") || file.Path != filepath.Join(b.Stack.Name, ".devices", name, key) {
				return failure("bundle device chunk path is invalid", nil)
			}
			if err := check(file); err != nil {
				return failure("bundle device chunk cannot be verified", err)
			}
		}
		for _, p := range d.Spec.Ports {
			if _, ok := d.Policies[p.Name]; !ok {
				return failure("bundle device launch policy is missing", fmt.Errorf("device %s, port %s", name, p.Name))
			}
		}
	}
	for _, m := range b.Machines {
		for _, a := range m.Spec.Devices {
			d, ok := b.Devices[deviceChunkName(b.Stack.Name, a.Source)]
			if !ok || d.Spec.ID != a.DeviceID {
				return failure("bundle machine device is missing", nil)
			}
			if a.Library != "" || !reflect.DeepEqual(a.Descriptor, d.Spec.Descriptor) {
				return failure("bundle machine device package metadata is invalid", fmt.Errorf("machine %s, device %s", m.Spec.Name, a.Name))
			}
		}
	}
	return nil
}

func (s Service) checkDeviceConflicts(ctx context.Context, b Bundle) error {
	all, err := s.Store.ListDevices(ctx)
	if err != nil {
		return err
	}
	for _, d := range b.Devices {
		for _, existing := range all {
			if existing.ID == d.Spec.ID || existing.Name == d.Spec.Name {
				return failure("restore device identity is already in use", identifier.ErrAmbiguous)
			}
		}
		if _, err := os.Lstat(filepath.Join(s.Store.Dir(), "devices", d.Spec.ID)); !errors.Is(err, os.ErrNotExist) {
			return failure("restore device storage already exists", err)
		}
	}
	return nil
}

func (s Service) restoreDevices(ctx context.Context, b Bundle, root *os.Root) (resultErr error) {
	for _, chunk := range b.Devices {
		d := chunk.Spec
		dir := filepath.Join(s.Store.Dir(), "devices", d.ID)
		if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		registered := false
		defer func() {
			if !registered {
				resultErr = errors.Join(resultErr, os.RemoveAll(dir))
			}
		}()
		for _, name := range chunk.Directories {
			if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
				return err
			}
		}
		for key, file := range chunk.Files {
			target := filepath.Join(dir, key)
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			if err := copyChunk(ctx, root, file, target); err != nil {
				return err
			}
		}
		if d.Descriptor.Filesystem {
			if err := os.MkdirAll(filepath.Join(dir, "files"), 0700); err != nil {
				return err
			}
		}
		for i := range d.Ports {
			d.Ports[i].Policy = chunk.Policies[d.Ports[i].Name]
		}
		if err := s.Store.AddDevice(ctx, d); err != nil {
			return err
		}
		registered = true
	}
	return nil
}

// Catalog device names may be qualified by their stack; bundle keys are local.
func deviceChunkName(stack, name string) string { return strings.TrimPrefix(name, stack+"/") }

// Resolve by immutable digest, never by the potentially mutable image tag or a
// captured host path. Resolve verifies package content and host compatibility.
func (s Service) resolveDevicePackage(ctx context.Context, d domain.VirtualDevice) (deviceartifact.Entry, error) {
	if !deviceartifact.ValidDigest(d.ImageDigest) {
		return deviceartifact.Entry{}, failure("checkpoint device has no pinned package", fmt.Errorf("device %s", d.Name))
	}
	if s.ResolveDevicePackage == nil {
		return deviceartifact.Entry{}, failure("checkpoint device package resolution is unavailable", nil)
	}
	entry, err := s.ResolveDevicePackage(ctx, d.ImageDigest)
	if err != nil {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "checkpoint device package is unavailable", Fields: []diagnostic.Field{{Label: "device", Value: d.Name}, {Label: "package digest", Value: d.ImageDigest}, {Label: "package reference", Value: d.Image}}, Hint: "pull or build the exact device package before retrying", Cause: err}
	}
	if entry.Digest != d.ImageDigest {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "checkpoint device package digest does not match", Fields: []diagnostic.Field{{Label: "device", Value: d.Name}, {Label: "expected digest", Value: d.ImageDigest}, {Label: "actual digest", Value: entry.Digest}}}
	}
	if entry.LibraryPath == "" {
		return deviceartifact.Entry{}, failure("checkpoint device package has no library path", fmt.Errorf("device %s, package %s", d.Name, d.ImageDigest))
	}
	if !reflect.DeepEqual(entry.Metadata.Device, d.Descriptor) {
		return deviceartifact.Entry{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "checkpoint device descriptor does not match its package", Fields: []diagnostic.Field{{Label: "device", Value: d.Name}, {Label: "package digest", Value: d.ImageDigest}}}
	}
	return entry, nil
}

// Resolve every device before registering any restored resources. The in-memory
// manifest receives destination cache paths; serialized snapshots never do.
func (s Service) resolveDevicePackages(ctx context.Context, b *Bundle) error {
	libraries := make(map[string]string)
	for name, chunk := range b.Devices {
		entry, err := s.resolveDevicePackage(ctx, chunk.Spec)
		if err != nil {
			return err
		}
		chunk.Spec.Library = entry.LibraryPath
		b.Devices[name] = chunk
		libraries[chunk.Spec.ID] = entry.LibraryPath
	}
	for name, chunk := range b.Machines {
		for i := range chunk.Spec.Devices {
			chunk.Spec.Devices[i].Library = libraries[chunk.Spec.Devices[i].DeviceID]
		}
		b.Machines[name] = chunk
	}
	return nil
}
