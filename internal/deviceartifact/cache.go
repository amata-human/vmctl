// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact

import (
	"encoding/json"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// ValidateCached checks the same immutable metadata as a remote pull, without I/O.
func ValidateCached(config, manifest, library []byte, digest string) (Bundle, error) {
	if !ValidDigest(digest) || Digest(manifest) != digest {
		return Bundle{}, Invalid("cached device manifest digest does not match", nil)
	}
	var m v1.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return Bundle{}, Invalid("cached device manifest is invalid", err)
	}
	if len(manifest) > MaxConfigSize || m.SchemaVersion != 2 || m.MediaType != types.OCIManifestSchema1 || m.ArtifactType != ArtifactType || m.Config.MediaType != ConfigMediaType || len(m.Layers) != 1 || (m.Layers[0].MediaType != LayerMediaType && m.Layers[0].MediaType != LegacyLayerMediaType) || m.Layers[0].Size <= 0 || m.Layers[0].Size > MaxLayerSize || len(m.Config.URLs) != 0 || len(m.Layers[0].URLs) != 0 {
		return Bundle{}, Invalid("cached artifact is not a supported device package", nil)
	}
	if m.Config.Digest.String() != Digest(config) || m.Config.Size != int64(len(config)) {
		return Bundle{}, Invalid("cached device metadata digest does not match", nil)
	}
	metadata, err := Decode(config)
	if err != nil {
		return Bundle{}, err
	}
	if err := ValidateLibrary(metadata, library); err != nil {
		return Bundle{}, err
	}
	return Bundle{Metadata: metadata, Config: config, Manifest: manifest, Library: library, Digest: digest}, nil
}
