// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	registryname "github.com/google/go-containerregistry/pkg/name"
)

// EnsureImage pins a verified, host-compatible package to this device identity.
// Existing references retain their saved manifest digest.
func (s Service) EnsureImage(ctx context.Context, stack, name, image string, parameters ...map[string]string) (domain.VirtualDevice, error) {
	return s.prepare(ctx, stack, name, origin{image: image, parameters: firstParameters(parameters)}, false)
}

// PrepareImage verifies a replacement without changing the saved device. New
// declarations are materialized normally; existing references remain pinned.
func (s Service) PrepareImage(ctx context.Context, stack, name, image string, parameters ...map[string]string) (domain.VirtualDevice, error) {
	return s.prepare(ctx, stack, name, origin{image: image, parameters: firstParameters(parameters)}, true)
}

// PrepareBuild builds source into the package cache on every call, reusing the
// cached package when its inputs are unchanged. Like a changed image reference, a changed package is verified and returned as a
// replacement without changing the saved device. New declarations are
// materialized normally; identical output keeps the saved package.
func (s Service) PrepareBuild(ctx context.Context, stack, name, source string, parameters ...map[string]string) (domain.VirtualDevice, error) {
	return s.prepare(ctx, stack, name, origin{build: source, parameters: firstParameters(parameters)}, true)
}

// origin is the declaration selecting a device's package: exactly one of a
// registry reference or a local source directory.
type origin struct {
	image, build string
	parameters   map[string]string
}

func firstParameters(parameters []map[string]string) map[string]string {
	if len(parameters) == 0 {
		return nil
	}
	return maps.Clone(parameters[0])
}

func (o origin) kind() string {
	if o.build != "" {
		return "build"
	}
	return "image"
}

func (s Service) prepare(ctx context.Context, stack, name string, declared origin, allowUpdate bool, preview ...bool) (_ domain.VirtualDevice, returnErr error) {
	release, err := s.Store.ClaimStackOperation(ctx, stack)
	if err != nil {
		return domain.VirtualDevice{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if err := s.Store.CheckStackActive(ctx, stack); err != nil {
		return domain.VirtualDevice{}, err
	}
	var empty domain.VirtualDevice
	if !ValidName(name) {
		return empty, failure("invalid local device name", nil)
	}
	var ref registryname.Reference
	if declared.image != "" {
		ref, err = ociregistry.ParseReference(declared.image, false)
		if err != nil {
			return empty, failure("device image reference is invalid", err)
		}
		declared.image = ref.Name()
	}
	existing, err := s.Resolve(ctx, stack+"/"+name)
	if err != nil && !errors.Is(err, identifier.ErrNotFound) {
		return empty, err
	}
	if err == nil {
		if !allowUpdate && !maps.Equal(existing.Parameters, declared.parameters) {
			return empty, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device parameters changed", Fields: []diagnostic.Field{{Label: "device", Value: existing.Name}}, Hint: "run 'vm stack up' to apply parameter changes and restart attached machines"}
		}
		if existing.Phase != "ready" {
			return empty, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device deletion is in progress", Fields: []diagnostic.Field{{Label: "device ID", Value: existing.ID}}, Hint: "retry 'vm stack down' to finish device cleanup"}
		}
		if !allowUpdate && (existing.Image != declared.image || existing.Build != declared.build) {
			return empty, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device declaration changed", Hint: "run 'vm stack down' before rebuilding the device"}
		}
		if existing.ImageDigest != "" && !deviceartifact.ValidDigest(existing.ImageDigest) {
			return empty, failure("device image digest is invalid", nil)
		}
	}
	if s.Packages == nil {
		return empty, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device package management is unavailable"}
	}
	var entry deviceartifact.Entry
	if declared.build != "" {
		entry, err = s.Packages.Build(ctx, devicepackage.BuildRequest{Source: declared.build})
	} else {
		entry, err = s.resolveImage(ctx, existing, ref)
	}
	if err != nil {
		return empty, err
	}
	if err := entry.Metadata.Device.ValidateParameters(declared.parameters); err != nil {
		return empty, err
	}
	if existing.ID == "" {
		if len(preview) != 0 && preview[0] {
			return planDevice(stack, name, declared, entry)
		}
		return s.create(ctx, stack, name, declared, entry)
	}
	return s.adopt(ctx, existing, declared, entry)
}

// resolveImage keeps an unchanged reference pinned to its saved digest.
func (s Service) resolveImage(ctx context.Context, existing domain.VirtualDevice, ref registryname.Reference) (deviceartifact.Entry, error) {
	target := ref.Name()
	pullRef := ref
	if existing.ID != "" && existing.Image == ref.Name() {
		target = existing.ImageDigest
		pullRef = ref.Context().Digest(existing.ImageDigest)
	}
	entry, err := s.Packages.Resolve(ctx, target)
	if errors.Is(err, identifier.ErrNotFound) {
		// A package fetched by tag is also usable by its manifest digest,
		// even when that exact reference has not been pulled before. Keep
		// reference lookup first because index digests map to child manifests.
		if digest, ok := pullRef.(registryname.Digest); ok {
			entry, err = s.Packages.Resolve(ctx, digest.DigestStr())
		}
	}
	if errors.Is(err, identifier.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		entry, err = s.Packages.Pull(ctx, pullRef)
	}
	return entry, err
}

// adopt returns the saved device when its package is unchanged, otherwise the
// verified replacement. Callers persist replacements as device image updates.
func (s Service) adopt(ctx context.Context, existing domain.VirtualDevice, declared origin, entry deviceartifact.Entry) (domain.VirtualDevice, error) {
	existing.Parameters = maps.Clone(declared.parameters)
	sameOrigin := existing.Image == declared.image && existing.Build == declared.build
	if sameOrigin && existing.ImageDigest == "" {
		// Devices built before build packages were cached have no digest.
		// Keep a matching artifact in place rather than restarting its guests.
		same, err := sameLibrary(existing.Library, entry.Metadata.Library.Digest)
		if err != nil {
			return domain.VirtualDevice{}, err
		}
		if same && reflect.DeepEqual(entry.Metadata.Device, existing.Descriptor) {
			return existing, s.checkFilesystem(existing)
		}
	}
	if sameOrigin && entry.Digest == existing.ImageDigest {
		if entry.LibraryPath != existing.Library || !reflect.DeepEqual(entry.Metadata.Device, existing.Descriptor) {
			return domain.VirtualDevice{}, failure("device "+declared.kind()+" does not match its saved identity", nil)
		}
		return existing, s.checkFilesystem(existing)
	}
	if sameOrigin && declared.image != "" {
		return domain.VirtualDevice{}, failure("device image does not match its saved identity", nil)
	}
	if !reflect.DeepEqual(entry.Metadata.Device, existing.Descriptor) {
		hint := "use an image with the same device descriptor or run 'vm stack down' before recreating the device"
		if declared.build != "" {
			hint = "keep the device's ports and interfaces unchanged or run 'vm stack down' before recreating the device"
		}
		return domain.VirtualDevice{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device " + declared.kind() + " is incompatible with its saved identity",
			Fields: []diagnostic.Field{{Label: "device", Value: existing.Name}}, Hint: hint}
	}
	machines, err := s.Store.List(ctx)
	if err != nil {
		return domain.VirtualDevice{}, err
	}
	for _, machine := range machines {
		for _, attachment := range machine.Devices {
			if attachment.DeviceID == existing.ID && !existing.Descriptor.Ports[attachment.Port].Chip {
				if err := checkImageGuest(entry.Metadata, machine); err != nil {
					return domain.VirtualDevice{}, err
				}
				break
			}
		}
	}
	existing.Image, existing.Build, existing.ImageDigest, existing.Library = declared.image, declared.build, entry.Digest, entry.LibraryPath
	return existing, s.checkFilesystem(existing)
}

// PlanImage and PlanBuild resolve packages and guest-visible descriptors without
// registering a device or creating its state directory.
func (s Service) PlanImage(ctx context.Context, stack, name, image string, parameters map[string]string) (domain.VirtualDevice, error) {
	return s.prepare(ctx, stack, name, origin{image: image, parameters: maps.Clone(parameters)}, true, true)
}

func (s Service) PlanBuild(ctx context.Context, stack, name, source string, parameters map[string]string) (domain.VirtualDevice, error) {
	return s.prepare(ctx, stack, name, origin{build: source, parameters: maps.Clone(parameters)}, true, true)
}

func planDevice(stack, name string, declared origin, entry deviceartifact.Entry) (domain.VirtualDevice, error) {
	id, err := identifier.New()
	if err != nil {
		return domain.VirtualDevice{}, unavailable("device identity could not be created", err)
	}
	d := domain.VirtualDevice{Parameters: maps.Clone(declared.parameters), ID: id, Name: stack + "/" + name, Stack: stack, Image: declared.image, Build: declared.build, ImageDigest: entry.Digest, Library: entry.LibraryPath, Descriptor: entry.Metadata.Device}
	if err := preparePorts(&d); err != nil {
		return domain.VirtualDevice{}, err
	}
	for i := range d.Ports {
		port := &d.Ports[i]
		port.PeerID, port.Network, port.Address, port.Server = port.Policy.PeerID, port.Policy.Network, port.Policy.Address, port.Policy.Server
		port.Lifecycle = []string{}
	}
	if err := d.HydrateLocalPeers(); err != nil {
		return domain.VirtualDevice{}, err
	}
	return d, nil
}

func (s Service) create(ctx context.Context, stack, name string, declared origin, entry deviceartifact.Entry) (domain.VirtualDevice, error) {
	d, err := planDevice(stack, name, declared, entry)
	if err != nil {
		return domain.VirtualDevice{}, err
	}
	return s.materialize(ctx, d)
}

// Materialize registers a new, fully checked plan, retaining its port identities.
// Store.AddDevice rejects a concurrently registered name or identity.
func (s Service) Materialize(ctx context.Context, d domain.VirtualDevice) (_ domain.VirtualDevice, returnErr error) {
	release, err := s.Store.ClaimStackOperation(ctx, d.Stack)
	if err != nil {
		return domain.VirtualDevice{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if err := s.Store.CheckStackActive(ctx, d.Stack); err != nil {
		return domain.VirtualDevice{}, err
	}
	for _, target := range []string{d.ID, d.Name} {
		existing, err := s.Resolve(ctx, target)
		if err == nil {
			return domain.VirtualDevice{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "planned device identity is already registered", Fields: []diagnostic.Field{{Label: "device", Value: d.Name}, {Label: "registered device ID", Value: existing.ID}}}
		}
		if !errors.Is(err, identifier.ErrNotFound) {
			return domain.VirtualDevice{}, err
		}
	}
	return s.materialize(ctx, d)
}

func (s Service) materialize(ctx context.Context, d domain.VirtualDevice) (domain.VirtualDevice, error) {
	directory := filepath.Join(s.Store.Dir(), "devices", d.ID)
	if err := s.prepareFilesystem(d); err != nil {
		return domain.VirtualDevice{}, errors.Join(err, os.RemoveAll(directory))
	}
	if err := s.Store.AddDevice(ctx, d); err != nil {
		return domain.VirtualDevice{}, errors.Join(err, os.RemoveAll(directory))
	}
	return s.Resolve(ctx, d.ID)
}

func sameLibrary(path, digest string) (bool, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is the daemon-owned artifact recorded for this device.
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device library cannot be read", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	return deviceartifact.Digest(data) == digest, nil
}
