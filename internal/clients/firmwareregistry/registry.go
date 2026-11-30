// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package firmwareregistry adapts OCI registries to the boot firmware package format.
package firmwareregistry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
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
	Keychain  authn.Keychain
	Transport http.RoundTripper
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
			code, hint = diagnostic.CodeNotFound, "check the firmware repository, tag, or digest"
		case http.StatusUnauthorized, http.StatusForbidden:
			code, hint = diagnostic.CodePermission, "run 'vm image login' for this registry and check repository permissions"
		case http.StatusBadRequest, http.StatusUnsupportedMediaType:
			code, hint = diagnostic.CodeInvalidInput, "check that the registry accepts OCI firmware artifacts"
		}
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
	}
	return &diagnostic.Error{Code: code, Summary: "firmware package " + operation + " failed", Fields: fields, Hint: hint, Cause: cause, CauseSensitive: true}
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
func (i image) ConfigName() (v1.Hash, error)   { return v1.NewHash(firmwareartifact.Digest(i.config)) }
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
	m.Config = v1.Descriptor{MediaType: firmwareartifact.ConfigMediaType, Digest: h, Size: int64(len(i.config))}
	m.ArtifactType = firmwareartifact.ArtifactType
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
	return v1.NewHash(firmwareartifact.Digest(b))
}
func (i image) Size() (int64, error) { b, err := i.RawManifest(); return int64(len(b)), err }

func encode(bundle firmwareartifact.Bundle) (v1.Image, error) {
	if err := bundle.Metadata.Validate(); err != nil {
		return nil, err
	}
	if err := firmwareartifact.ValidateFirmware(bundle.Metadata, bundle.Firmware); err != nil {
		return nil, err
	}
	config, err := firmwareartifact.Encode(bundle.Metadata)
	if err != nil {
		return nil, err
	}
	layer, err := firmwareartifact.EncodeLayer(bundle.Firmware)
	if err != nil {
		return nil, err
	}
	base, err := mutate.AppendLayers(empty.Image, static.NewLayer(layer, firmwareartifact.LayerMediaType))
	if err != nil {
		return nil, err
	}
	base = mutate.MediaType(base, types.OCIManifestSchema1)
	return image{Image: base, config: config}, nil
}

func (c Client) Push(ctx context.Context, ref name.Reference, bundles []firmwareartifact.Bundle, replace bool) (string, error) {
	if _, ok := ref.(name.Tag); !ok {
		return "", firmwareartifact.Invalid("firmware push requires a tagged registry reference", nil)
	}
	if len(bundles) == 0 || len(bundles) > 2 {
		return "", firmwareartifact.Invalid("firmware push requires one or two guest architecture packages", nil)
	}
	var images []v1.Image
	var adds []mutate.IndexAddendum
	seen := make(map[string]bool)
	for _, bundle := range bundles {
		if !firmwareartifact.CompatibleRelease(bundles[0].Metadata, bundle.Metadata) {
			return "", firmwareartifact.Invalid("firmware package variants must describe the same release", nil)
		}
		platform := bundle.Metadata.Platform
		if seen[platform.Architecture] {
			return "", firmwareartifact.Invalid("firmware package guest architecture is repeated", nil)
		}
		seen[platform.Architecture] = true
		img, err := encode(bundle)
		if err != nil {
			return "", registryError("encoding", ref, err)
		}
		images = append(images, img)
		adds = append(adds, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: platform.OS, Architecture: platform.Architecture, Variant: platform.Variant}, ArtifactType: firmwareartifact.ArtifactType}})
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
			return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "remote firmware tag already selects different content", Fields: []diagnostic.Field{{Label: "reference", Value: ref.Name()}}, Hint: "choose a new release tag or use '--replace'"}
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

func (c Client) Pull(ctx context.Context, ref name.Reference, platform firmwareartifact.Platform) (firmwareartifact.Bundle, error) {
	options := append(c.options(ctx), remote.WithPlatform(v1.Platform{OS: platform.OS, Architecture: platform.Architecture, Variant: platform.Variant}))
	// Resolve a mutable tag exactly once. All subsequent fetches use digests.
	desc, err := remote.Get(ref, options...)
	if err != nil {
		return firmwareartifact.Bundle{}, registryError("pull", ref, err)
	}
	pinned := ref.Context().Digest(desc.Digest.String())
	img, err := remote.Image(pinned, options...)
	if err != nil {
		return firmwareartifact.Bundle{}, registryError("platform selection", pinned, err)
	}
	bundle, err := inspectImage(img)
	if err != nil {
		return bundle, registryError("inspection", pinned, err)
	}
	if err := firmwareartifact.CheckPlatform(bundle.Metadata, platform.OS, platform.Architecture); err != nil {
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
	data, readErr := io.ReadAll(io.LimitReader(r, firmwareartifact.MaxLayerSize+1))
	if err := errors.Join(readErr, r.Close()); err != nil {
		return bundle, registryError("pull", pinned, err)
	}
	var manifest v1.Manifest
	if err := json.Unmarshal(bundle.Manifest, &manifest); err != nil {
		return bundle, registryError("inspection", pinned, err)
	}
	if int64(len(data)) != manifest.Layers[0].Size || firmwareartifact.Digest(data) != manifest.Layers[0].Digest.String() {
		return bundle, firmwareartifact.Invalid("firmware package layer does not match its digest and size", nil)
	}
	bundle.Firmware, err = firmwareartifact.DecodeLayer(bundle.Metadata, data)
	if err != nil {
		return bundle, registryError("unpacking", pinned, err)
	}
	return bundle, nil
}

func inspectImage(img v1.Image) (firmwareartifact.Bundle, error) {
	var b firmwareartifact.Bundle
	manifest, err := img.RawManifest()
	if err != nil {
		return b, err
	}
	if len(manifest) > firmwareartifact.MaxConfigSize {
		return b, firmwareartifact.Invalid("firmware package manifest exceeds the supported size", nil)
	}
	expected, err := img.Digest()
	if err != nil {
		return b, err
	}
	if expected.String() != firmwareartifact.Digest(manifest) {
		return b, firmwareartifact.Invalid("firmware package manifest does not match its digest", nil)
	}
	var m v1.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return b, err
	}
	if m.SchemaVersion != 2 || m.MediaType != types.OCIManifestSchema1 || m.ArtifactType != firmwareartifact.ArtifactType || m.Config.MediaType != firmwareartifact.ConfigMediaType || m.Config.Size <= 0 || m.Config.Size > firmwareartifact.MaxConfigSize || len(m.Layers) != 1 || m.Layers[0].MediaType != firmwareartifact.LayerMediaType || m.Layers[0].Size <= 0 || m.Layers[0].Size > firmwareartifact.MaxLayerSize || len(m.Layers[0].URLs) != 0 || len(m.Config.URLs) != 0 {
		return b, firmwareartifact.Invalid("registry artifact is not a supported firmware package", nil)
	}
	config, err := img.RawConfigFile()
	if err != nil {
		return b, err
	}
	if int64(len(config)) != m.Config.Size || firmwareartifact.Digest(config) != m.Config.Digest.String() {
		return b, firmwareartifact.Invalid("firmware package metadata does not match its digest and size", nil)
	}
	metadata, err := firmwareartifact.Decode(config)
	if err != nil {
		return b, err
	}
	return firmwareartifact.Bundle{Metadata: metadata, Config: config, Manifest: manifest, Digest: firmwareartifact.Digest(manifest)}, nil
}

func (c Client) List(ctx context.Context, repo name.Repository) ([]firmwareartifact.Entry, error) {
	options := c.options(ctx)
	tags, err := remote.List(repo, options...)
	if err != nil {
		return nil, registryError("listing", repo.Tag("latest"), err)
	}
	sort.Strings(tags)
	entries := make([]firmwareartifact.Entry, 0)
	for _, tag := range tags {
		ref := repo.Tag(tag)
		desc, err := remote.Get(ref, options...)
		if err != nil {
			return nil, registryError("listing", ref, err)
		}
		refs := []name.Reference{repo.Digest(desc.Digest.String())}
		if desc.MediaType == types.OCIImageIndex || desc.MediaType == types.DockerManifestList {
			if len(desc.Manifest) > firmwareartifact.MaxConfigSize {
				return nil, firmwareartifact.Invalid("firmware package index exceeds the supported size", nil)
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
			entries = append(entries, firmwareartifact.Entry{Reference: ref.Name(), Digest: b.Digest, Metadata: b.Metadata})
		}
	}
	return entries, nil
}
