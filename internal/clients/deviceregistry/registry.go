// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package deviceregistry adapts OCI registries to the native device package format.
package deviceregistry

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"net/http"
	"sort"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

type Client struct {
	Compression compress.Settings
	Keychain    authn.Keychain
	Transport   http.RoundTripper
}

func (c Client) options(ctx context.Context) []remote.Option {
	o := []remote.Option{remote.WithContext(ctx), remote.WithJobs(1)}
	if c.Keychain != nil {
		o = append(o, remote.WithAuthFromKeychain(c.Keychain))
	}
	if c.Transport != nil {
		o = append(o, remote.WithTransport(c.Transport))
	}
	return o
}

func registryError(operation string, ref name.Reference, cause error) error {
	var diagnosticError *diagnostic.Error
	if errors.As(cause, &diagnosticError) {
		return cause
	}
	code := diagnostic.CodeUnavailable
	fields := []diagnostic.Field{{Label: "reference", Value: ref.Name()}}
	hint := "check registry connectivity and retry"
	var response *transport.Error
	if errors.As(cause, &response) {
		fields = append(fields, diagnostic.Field{Label: "registry status", Value: strconv.Itoa(response.StatusCode)})
		switch response.StatusCode {
		case http.StatusNotFound:
			code, hint = diagnostic.CodeNotFound, "check the device repository, tag, or digest"
		case http.StatusUnauthorized, http.StatusForbidden:
			code, hint = diagnostic.CodePermission, "run 'vm image login' for this registry and check repository permissions"
		case http.StatusBadRequest, http.StatusUnsupportedMediaType:
			code, hint = diagnostic.CodeInvalidInput, "check that the registry accepts OCI device artifacts"
		}
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
	}
	return &diagnostic.Error{Code: code, Summary: "device package " + operation + " failed", Fields: fields, Hint: hint, Cause: cause, CauseSensitive: true}
}

func absent(err error) bool {
	var e *transport.Error
	return errors.As(err, &e) && e.StatusCode == http.StatusNotFound
}

type image struct {
	v1.Image
	config []byte
}

func (i image) RawConfigFile() ([]byte, error) { return i.config, nil }
func (i image) ConfigName() (v1.Hash, error)   { return v1.NewHash(deviceartifact.Digest(i.config)) }
func (i image) Manifest() (*v1.Manifest, error) {
	m, err := i.Image.Manifest()
	if err != nil {
		return nil, err
	}
	m = m.DeepCopy()
	h, err := i.ConfigName()
	if err != nil {
		return nil, err
	}
	m.Config = v1.Descriptor{MediaType: deviceartifact.ConfigMediaType, Digest: h, Size: int64(len(i.config))}
	m.ArtifactType = deviceartifact.ArtifactType
	return m, nil
}
func (i image) RawManifest() ([]byte, error) {
	m, err := i.Manifest()
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}
func (i image) Digest() (v1.Hash, error) {
	b, err := i.RawManifest()
	if err != nil {
		return v1.Hash{}, err
	}
	return v1.NewHash(deviceartifact.Digest(b))
}
func (i image) Size() (int64, error) { b, err := i.RawManifest(); return int64(len(b)), err }

func encode(bundle deviceartifact.Bundle, settings ...compress.Settings) (v1.Image, error) {
	if err := bundle.Metadata.Validate(); err != nil {
		return nil, err
	}
	if err := deviceartifact.ValidateLibrary(bundle.Metadata, bundle.Library); err != nil {
		return nil, err
	}
	config, err := deviceartifact.Encode(bundle.Metadata)
	if err != nil {
		return nil, err
	}
	layer, err := deviceartifact.EncodeLayer(bundle.Library, settings...)
	if err != nil {
		return nil, err
	}
	base, err := mutate.AppendLayers(empty.Image, static.NewLayer(layer, deviceartifact.LayerMediaType))
	if err != nil {
		return nil, err
	}
	base = mutate.MediaType(base, types.OCIManifestSchema1)
	return image{Image: base, config: config}, nil
}

// Encode supplies the single-platform manifest and digest that Push would
// publish, so a locally built package is addressed exactly like a pulled one.
func Encode(bundle deviceartifact.Bundle, settings ...compress.Settings) (deviceartifact.Bundle, error) {
	img, err := encode(bundle, settings...)
	if err != nil {
		return deviceartifact.Bundle{}, err
	}
	config, err := img.RawConfigFile()
	if err != nil {
		return deviceartifact.Bundle{}, deviceartifact.Invalid("device package metadata cannot be encoded", err)
	}
	manifest, err := img.RawManifest()
	if err != nil {
		return deviceartifact.Bundle{}, deviceartifact.Invalid("device package manifest cannot be encoded", err)
	}
	return deviceartifact.ValidateCached(config, manifest, bundle.Library, deviceartifact.Digest(manifest))
}

func (c Client) Push(ctx context.Context, ref name.Reference, bundles []deviceartifact.Bundle, replace bool) (string, error) {
	if _, ok := ref.(name.Tag); !ok {
		return "", deviceartifact.Invalid("device push requires a tagged registry reference", nil)
	}
	if len(bundles) == 0 || len(bundles) > 2 {
		return "", deviceartifact.Invalid("device push requires one or two host-platform packages", nil)
	}
	var images []v1.Image
	var adds []mutate.IndexAddendum
	seen := make(map[string]bool)
	for _, bundle := range bundles {
		if !deviceartifact.CompatibleRelease(bundles[0].Metadata, bundle.Metadata) {
			return "", deviceartifact.Invalid("device package variants must describe the same release", nil)
		}
		platform := bundle.Metadata.Platform
		if seen[platform.Architecture] {
			return "", deviceartifact.Invalid("device package host platform is repeated", nil)
		}
		seen[platform.Architecture] = true
		img, err := encode(bundle, c.Compression)
		if err != nil {
			return "", registryError("encoding", ref, err)
		}
		images = append(images, img)
		adds = append(adds, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: platform.OS, Architecture: platform.Architecture, Variant: platform.Variant}, ArtifactType: deviceartifact.ArtifactType}})
	}
	idx := mutate.IndexMediaType(mutate.AppendManifests(empty.Index, adds...), types.OCIImageIndex)
	var digest v1.Hash
	var err error
	if len(images) == 1 {
		digest, err = images[0].Digest()
	} else {
		digest, err = idx.Digest()
	}
	if err != nil {
		return "", registryError("encoding", ref, err)
	}
	options := c.options(ctx)
	existing, err := remote.Get(ref, options...)
	if err == nil {
		if existing.Digest == digest {
			return digest.String(), nil
		}
		if !replace {
			return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "remote device tag already selects different content", Fields: []diagnostic.Field{{Label: "reference", Value: ref.Name()}}, Hint: "choose a new release tag or use '--replace'"}
		}
	} else if !absent(err) {
		return "", registryError("inspection", ref, err)
	}
	if len(images) == 1 {
		err = remote.Write(ref, images[0], options...)
	} else {
		err = remote.WriteIndex(ref, idx, options...)
	}
	if err != nil {
		return "", registryError("push", ref, err)
	}
	return digest.String(), nil
}

func (c Client) Pull(ctx context.Context, ref name.Reference, platform deviceartifact.Platform) (deviceartifact.Bundle, error) {
	options := append(c.options(ctx), remote.WithPlatform(v1.Platform{OS: platform.OS, Architecture: platform.Architecture, Variant: platform.Variant}))
	// Resolve a mutable tag exactly once. All subsequent fetches use digests.
	desc, err := remote.Get(ref, options...)
	if err != nil {
		return deviceartifact.Bundle{}, registryError("pull", ref, err)
	}
	pinned := ref.Context().Digest(desc.Digest.String())
	img, err := remote.Image(pinned, options...)
	if err != nil {
		return deviceartifact.Bundle{}, registryError("platform selection", pinned, err)
	}
	bundle, err := inspectImage(img)
	if err != nil {
		return bundle, registryError("inspection", pinned, err)
	}
	if err := deviceartifact.CheckHost(bundle.Metadata, platform.OS, platform.Architecture); err != nil {
		return bundle, err
	}
	layers, err := img.Layers()
	if err != nil {
		return bundle, registryError("pull", pinned, err)
	}
	r, err := layers[0].Compressed()
	if err != nil {
		return bundle, registryError("pull", pinned, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(r, deviceartifact.MaxLayerSize+1))
	if err := errors.Join(readErr, r.Close()); err != nil {
		return bundle, registryError("pull", pinned, err)
	}
	var manifest v1.Manifest
	if err := json.Unmarshal(bundle.Manifest, &manifest); err != nil {
		return bundle, registryError("inspection", pinned, err)
	}
	if int64(len(data)) != manifest.Layers[0].Size || deviceartifact.Digest(data) != manifest.Layers[0].Digest.String() {
		return bundle, deviceartifact.Invalid("device package layer does not match its digest and size", nil)
	}
	format := compress.Format
	if manifest.Layers[0].MediaType == deviceartifact.LegacyLayerMediaType {
		format = compress.LegacyFormat
	}
	bundle.Library, err = deviceartifact.DecodeLayer(bundle.Metadata, data, format)
	if err != nil {
		return bundle, registryError("unpacking", pinned, err)
	}
	return bundle, nil
}

func inspectImage(img v1.Image) (deviceartifact.Bundle, error) {
	var b deviceartifact.Bundle
	manifest, err := img.RawManifest()
	if err != nil {
		return b, err
	}
	if len(manifest) > deviceartifact.MaxConfigSize {
		return b, deviceartifact.Invalid("device package manifest exceeds the supported size", nil)
	}
	expected, err := img.Digest()
	if err != nil {
		return b, err
	}
	if expected.String() != deviceartifact.Digest(manifest) {
		return b, deviceartifact.Invalid("device package manifest does not match its digest", nil)
	}
	var m v1.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return b, err
	}
	if m.SchemaVersion != 2 || m.MediaType != types.OCIManifestSchema1 || m.ArtifactType != deviceartifact.ArtifactType || m.Config.MediaType != deviceartifact.ConfigMediaType || m.Config.Size <= 0 || m.Config.Size > deviceartifact.MaxConfigSize || len(m.Layers) != 1 || (m.Layers[0].MediaType != deviceartifact.LayerMediaType && m.Layers[0].MediaType != deviceartifact.LegacyLayerMediaType) || m.Layers[0].Size <= 0 || m.Layers[0].Size > deviceartifact.MaxLayerSize || len(m.Layers[0].URLs) != 0 || len(m.Config.URLs) != 0 {
		return b, deviceartifact.Invalid("registry artifact is not a supported device package", nil)
	}
	config, err := img.RawConfigFile()
	if err != nil {
		return b, err
	}
	if int64(len(config)) != m.Config.Size || deviceartifact.Digest(config) != m.Config.Digest.String() {
		return b, deviceartifact.Invalid("device package metadata does not match its digest and size", nil)
	}
	metadata, err := deviceartifact.Decode(config)
	if err != nil {
		return b, err
	}
	return deviceartifact.Bundle{Metadata: metadata, Config: config, Manifest: manifest, Digest: deviceartifact.Digest(manifest)}, nil
}

func (c Client) List(ctx context.Context, repo name.Repository) ([]deviceartifact.Entry, error) {
	options := c.options(ctx)
	tags, err := remote.List(repo, options...)
	if err != nil {
		return nil, registryError("listing", repo.Tag("latest"), err)
	}
	sort.Strings(tags)
	entries := make([]deviceartifact.Entry, 0)
	for _, tag := range tags {
		ref := repo.Tag(tag)
		desc, err := remote.Get(ref, options...)
		if err != nil {
			return nil, registryError("listing", ref, err)
		}
		refs := []name.Reference{repo.Digest(desc.Digest.String())}
		if desc.MediaType == types.OCIImageIndex || desc.MediaType == types.DockerManifestList {
			if len(desc.Manifest) > deviceartifact.MaxConfigSize {
				return nil, deviceartifact.Invalid("device package index exceeds the supported size", nil)
			}
			var idx v1.IndexManifest
			if err := json.Unmarshal(desc.Manifest, &idx); err != nil {
				return nil, registryError("listing", ref, err)
			}
			refs = nil
			for _, child := range idx.Manifests {
				refs = append(refs, repo.Digest(child.Digest.String()))
			}
		}
		for _, child := range refs {
			img, err := remote.Image(child, options...)
			if err != nil {
				return nil, registryError("listing", child, err)
			}
			b, err := inspectImage(img)
			if err != nil {
				return nil, registryError("inspection", child, err)
			}
			entries = append(entries, deviceartifact.Entry{Reference: ref.Name(), Digest: b.Digest, Metadata: b.Metadata})
		}
	}
	return entries, nil
}
