// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/sparsefile"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"golang.org/x/sync/errgroup"
)

const (
	LabelArtifactHash        = "io.vm.image.hash"
	LabelArtifactSchema      = "io.vm.image.schema"
	LabelArtifactManifest    = "io.vm.image.manifest"
	LabelBuildInput          = "io.vm.image.build-input"
	ArtifactSchema           = "vm.image/registry/v3"
	RegistryV2ArtifactSchema = "vm.image/registry/v2"

	legacyLabelArtifactHash      = "dev.awrenn.vm.image.hash"
	legacyLabelArtifactSchema    = "dev.awrenn.vm.image.schema"
	LegacyRegistryArtifactSchema = "vm.image/v1"

	maximumManifestSize    = 1 << 20
	maximumConfigSize      = 1 << 20
	maximumLegacyLayerSize = int64(17 << 40)
	maximumV3BlobOverhead  = int64(64 << 20)
	maximumV3BlobSize      = registryChunkPayloadSize + maximumV3BlobOverhead
	parallelLayerJobs      = 4
)

type TagConflictError struct {
	Reference string
	Existing  string
	Wanted    string
}

func (e *TagConflictError) Error() string {
	return "remote image tag already selects different content"
}

type BlobMetadata struct {
	Digest       string `json:"digest"`
	Size         int64  `json:"size"`
	LogicalLayer int    `json:"logical_layer"`
	Part         int    `json:"part"`
}

type Metadata struct {
	VMHash         string               `json:"vm_hash"`
	Arch           string               `json:"arch"`
	ManifestDigest string               `json:"manifest_digest"`
	Blobs          []BlobMetadata       `json:"blobs"`
	BuildInput     *buildinput.Metadata `json:"build_input,omitempty"`
}

type Service struct {
	Compression compress.Settings
	Keychain    authn.Keychain
	Transport   http.RoundTripper
}

// Inspect reads and validates a remote VM image manifest and config without
// downloading any image layer payloads.
func (s Service) Inspect(ctx context.Context, reference name.Reference) (Metadata, error) {
	image, err := remote.Image(reference, s.options(ctx)...)
	if err != nil {
		return Metadata{}, fmt.Errorf("read remote image: %w", err)
	}
	mediaType, err := image.MediaType()
	if err != nil {
		return Metadata{}, fmt.Errorf("read OCI manifest media type: %w", err)
	}
	if mediaType != types.OCIManifestSchema1 && mediaType != types.DockerManifestSchema2 {
		return Metadata{}, fmt.Errorf("unsupported OCI manifest media type %q", mediaType)
	}
	rawManifest, err := image.RawManifest()
	if err != nil {
		return Metadata{}, fmt.Errorf("read OCI manifest: %w", err)
	}
	if len(rawManifest) < 1 || len(rawManifest) > maximumManifestSize {
		return Metadata{}, fmt.Errorf("OCI manifest size is outside the supported range")
	}
	rawConfig, err := image.RawConfigFile()
	if err != nil {
		return Metadata{}, fmt.Errorf("read OCI image config: %w", err)
	}
	if len(rawConfig) < 1 || len(rawConfig) > maximumConfigSize {
		return Metadata{}, fmt.Errorf("OCI image config size is outside the supported range")
	}
	config, err := image.ConfigFile()
	if err != nil {
		return Metadata{}, fmt.Errorf("read OCI image config: %w", err)
	}
	schema := config.Config.Labels[LabelArtifactSchema]
	vmHash := config.Config.Labels[LabelArtifactHash]
	if schema == "" && config.Config.Labels[legacyLabelArtifactSchema] == LegacyRegistryArtifactSchema {
		schema = LegacyRegistryArtifactSchema
		vmHash = config.Config.Labels[legacyLabelArtifactHash]
	}
	if schema != ArtifactSchema && schema != RegistryV2ArtifactSchema && schema != LegacyRegistryArtifactSchema {
		return Metadata{}, fmt.Errorf("OCI image config does not identify a vm image artifact")
	}
	if vmHash == "" {
		return Metadata{}, fmt.Errorf("OCI image config does not identify a vm image artifact")
	}
	return metadataForImage(image, vmHash, fromOCIArchitecture(config.Architecture))
}

func (s Service) Push(ctx context.Context, reference name.Reference, vmiPath, vmHash, architecture string, replace bool) (_ Metadata, returnErr error) {
	image, cleanup, err := imageFromVMI(ctx, vmiPath, vmHash, architecture, s.Compression)
	if err != nil {
		return Metadata{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, cleanup()) }()
	return s.pushImage(ctx, reference, image, vmHash, architecture, replace)
}

// PushBundle encodes OCI blobs directly from a verified immutable disk chain.
// The caller owns directory and must remove it after the transfer completes.
func (s Service) PushBundle(ctx context.Context, reference name.Reference, bundle imageartifact.Bundle, directory string, replace bool) (Metadata, error) {
	image, err := imageFromBundle(ctx, bundle, directory, productionChunkPolicy(), s.Compression)
	if err != nil {
		return Metadata{}, err
	}
	return s.pushImage(ctx, reference, image, bundle.Image.Hash, bundle.Image.Arch, replace)
}

func (s Service) pushImage(ctx context.Context, reference name.Reference, image v1.Image, vmHash, architecture string, replace bool) (Metadata, error) {
	digest, err := image.Digest()
	if err != nil {
		return Metadata{}, fmt.Errorf("calculate OCI manifest digest: %w", err)
	}
	options := s.options(ctx)
	existing, headErr := remote.Head(reference, options...)
	if headErr == nil {
		if existing.Digest == digest {
			return metadataForImage(image, vmHash, architecture)
		}
		if !replace {
			return Metadata{}, &TagConflictError{Reference: reference.Name(), Existing: existing.Digest.String(), Wanted: digest.String()}
		}
	} else if !isStatus(headErr, http.StatusNotFound) {
		return Metadata{}, fmt.Errorf("inspect remote image tag: %w", headErr)
	}
	if err := remote.Write(reference, image, options...); err != nil {
		return Metadata{}, fmt.Errorf("write remote image: %w", err)
	}
	published, err := remote.Head(reference, options...)
	if err != nil {
		return Metadata{}, fmt.Errorf("verify published remote image: %w", err)
	}
	if published.Digest != digest {
		return Metadata{}, fmt.Errorf("published manifest digest is %s; expected %s", published.Digest, digest)
	}
	return metadataForImage(image, vmHash, architecture)
}

// Pull retains the file-artifact API for callers explicitly requesting a VMI.
// Managed registry transfers use PullBundle and publish the decoded chain.
func (s Service) Pull(ctx context.Context, reference name.Reference, destination string) (_ Metadata, returnErr error) {
	temporary, err := os.MkdirTemp(filepath.Dir(destination), ".vm-registry-pull-")
	if err != nil {
		return Metadata{}, fmt.Errorf("create temporary vm image blob storage: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, os.RemoveAll(temporary)) }()
	bundle, metadata, err := s.PullBundle(ctx, reference, temporary)
	if err != nil {
		return Metadata{}, err
	}
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- destination is the explicit caller-selected artifact output path
	if err != nil {
		return Metadata{}, fmt.Errorf("create downloaded vm image artifact: %w", err)
	}
	writeErr := imageartifact.WriteWithSettings(output, bundle.Image, s.Compression, bundle.Layers)
	if writeErr == nil {
		writeErr = output.Sync()
	}
	writeErr = errors.Join(writeErr, output.Close())
	if writeErr != nil {
		cleanupErr := os.Remove(destination)
		if errors.Is(cleanupErr, os.ErrNotExist) {
			cleanupErr = nil
		}
		return Metadata{}, errors.Join(fmt.Errorf("assemble downloaded vm image artifact: %w", writeErr), cleanupErr)
	}
	return metadata, nil
}

// PullBundle downloads and verifies a chain without rebuilding a VMI archive.
// The caller supplies a private directory and owns all returned disk paths,
// including cleanup after success or failure.
func (s Service) PullBundle(ctx context.Context, reference name.Reference, directory string) (imageartifact.Bundle, Metadata, error) {
	image, err := remote.Image(reference, s.options(ctx)...)
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read remote image: %w", err)
	}
	mediaType, err := image.MediaType()
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read OCI manifest media type: %w", err)
	}
	if mediaType != types.OCIManifestSchema1 && mediaType != types.DockerManifestSchema2 {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("unsupported OCI manifest media type %q", mediaType)
	}
	rawManifest, err := image.RawManifest()
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read OCI manifest: %w", err)
	}
	if len(rawManifest) > maximumManifestSize {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("OCI manifest exceeds %d bytes", maximumManifestSize)
	}
	manifest, err := image.Manifest()
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("decode OCI manifest: %w", err)
	}
	rawConfig, err := image.RawConfigFile()
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read OCI image config: %w", err)
	}
	if len(rawConfig) < 1 || len(rawConfig) > maximumConfigSize {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("OCI image config size is outside the supported range")
	}
	config, err := image.ConfigFile()
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read OCI image config: %w", err)
	}
	schema := config.Config.Labels[LabelArtifactSchema]
	vmHash := config.Config.Labels[LabelArtifactHash]
	encodedChain := config.Config.Labels[LabelArtifactManifest]
	buildMetadata, err := buildInputFromConfig(config)
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, err
	}
	if schema != ArtifactSchema && schema != RegistryV2ArtifactSchema {
		return s.pullLegacyBundle(ctx, image, manifest, config, directory, buildMetadata)
	}
	if vmHash == "" || encodedChain == "" {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("OCI image config does not identify a vm image artifact")
	}
	var normalized normalizedRegistryManifest
	var maximumBlobSize int64
	switch schema {
	case ArtifactSchema:
		var chain registryManifestV3
		if err := decodeRegistryManifest(encodedChain, &chain); err != nil {
			return imageartifact.Bundle{}, Metadata{}, err
		}
		normalized, err = normalizeV3(chain)
		maximumBlobSize = maximumV3BlobSize
	case RegistryV2ArtifactSchema:
		var chain registryManifestV2
		if err := decodeRegistryManifest(encodedChain, &chain); err != nil {
			return imageartifact.Bundle{}, Metadata{}, err
		}
		normalized, err = normalizeV2(chain)
		maximumBlobSize = maximumLegacyLayerSize
	}
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, err
	}
	if normalized.topHash != vmHash {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("OCI vm image manifest does not match its config")
	}
	return pullRegistryImage(ctx, image, manifest, config, directory, vmHash, normalized, maximumBlobSize, buildMetadata)
}

func decodeRegistryManifest(encoded string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode OCI vm image manifest: %w", err)
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return fmt.Errorf("decode OCI vm image manifest: trailing JSON value")
	}
	return nil
}

func pullRegistryImage(
	ctx context.Context,
	image v1.Image,
	manifest *v1.Manifest,
	config *v1.ConfigFile,
	directory, vmHash string,
	chain normalizedRegistryManifest,
	maximumBlobSize int64,
	buildMetadata *buildinput.Metadata,
) (imageartifact.Bundle, Metadata, error) {
	physicalCount := len(chain.physicalBlobs)
	if physicalCount < 1 || physicalCount > maximumPhysicalBlobCount || len(manifest.Layers) != physicalCount || len(config.RootFS.DiffIDs) != physicalCount {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("OCI manifest, config, and vm image blob counts do not match")
	}
	for _, descriptor := range manifest.Layers {
		if (descriptor.MediaType != types.MediaType(compress.OCILayerMediaType) && descriptor.MediaType != types.MediaType(compress.LegacyOCILayerMediaType)) || descriptor.Size < 1 || descriptor.Size > maximumBlobSize {
			return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("vm image blob descriptor is invalid")
		}
	}
	architecture := fromOCIArchitecture(config.Architecture)
	if architecture != chain.layers[len(chain.layers)-1].Hardware.Arch {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("OCI architecture does not match the vm image manifest")
	}
	layers, err := image.Layers()
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read vm image blobs: %w", err)
	}
	if len(layers) != physicalCount {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("read vm image blobs: received %d blobs; expected %d", len(layers), physicalCount)
	}
	temporary := directory
	archives, err := downloadPhysicalLayers(ctx, layers, manifest.Layers, config.RootFS.DiffIDs, temporary)
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, err
	}
	extractionRoot := filepath.Join(temporary, "bundle")
	chainImages := make([]domain.Image, len(chain.layers))
	starts := make([]int, len(chain.layers))
	for index := 1; index < len(starts); index++ {
		starts[index] = starts[index-1] + chain.blobCounts[index-1]
	}
	group, groupContext := errgroup.WithContext(ctx)
	group.SetLimit(parallelLayerJobs)
	for index := range chain.layers {
		index := index
		group.Go(func() error {
			decoded, err := reconstructLogicalLayer(
				groupContext, chain.layers[index], chain.chunkSize,
				chain.physicalBlobs[starts[index]:starts[index]+chain.blobCounts[index]],
				archives[starts[index]:starts[index]+chain.blobCounts[index]], extractionRoot,
			)
			if err != nil {
				return fmt.Errorf("decode downloaded vm image layer %q: %w", chain.layers[index].Hash, err)
			}
			chainImages[index] = decoded
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return imageartifact.Bundle{}, Metadata{}, err
	}
	top := chainImages[len(chainImages)-1]
	top.Tag, top.Version, top.CreatedAt = "registry/import", 1, time.Unix(0, 0).UTC()
	top.BuildInput = buildMetadata
	chainImages[len(chainImages)-1] = top
	metadata, err := metadataForPulledImage(image, vmHash, architecture, manifest, chain.blobCounts, buildMetadata)
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, err
	}
	return imageartifact.Bundle{
		Image: top, Layers: chainImages,
		Source: imageartifact.Source{Name: top.Tag, Version: top.Version, CreatedAt: top.CreatedAt, BuildInput: buildMetadata},
	}, metadata, nil
}

func downloadPhysicalLayers(ctx context.Context, layers []v1.Layer, descriptors []v1.Descriptor, diffIDs []v1.Hash, root string) ([]string, error) {
	return downloadPhysicalLayersWithJobs(ctx, layers, descriptors, diffIDs, root, parallelLayerJobs)
}

func downloadPhysicalLayersWithJobs(ctx context.Context, layers []v1.Layer, descriptors []v1.Descriptor, diffIDs []v1.Hash, root string, workers int) ([]string, error) {
	if len(layers) < 1 || len(descriptors) != len(layers) || len(diffIDs) != len(layers) {
		return nil, fmt.Errorf("vm image blob download plan is invalid")
	}
	if workers < 1 {
		return nil, fmt.Errorf("vm image blob download concurrency must be positive")
	}
	archives := make([]string, len(layers))
	jobs := make(chan int, len(layers))
	for index := range layers {
		archives[index] = filepath.Join(root, fmt.Sprintf("blob-%06d.tar."+compress.Format, index))
		jobs <- index
	}
	close(jobs)
	group, groupContext := errgroup.WithContext(ctx)
	workers = min(workers, len(layers))
	for range workers {
		group.Go(func() error {
			for {
				if err := groupContext.Err(); err != nil {
					return nil
				}
				index, ok := <-jobs
				if !ok {
					return nil
				}
				if err := downloadLayer(groupContext, layers[index], descriptors[index], diffIDs[index], archives[index]); err != nil {
					return fmt.Errorf("download vm image blob %d: %w", index, err)
				}
			}
		})
	}
	if err := group.Wait(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return archives, nil
}

func reconstructLogicalLayer(ctx context.Context, layer imageartifact.Layer, chunkSize int64, blobs []physicalBlob, archives []string, root string) (domain.Image, error) {
	if len(blobs) != len(archives) || len(blobs) < 1 {
		return domain.Image{}, fmt.Errorf("downloaded vm image layer has an invalid blob plan")
	}
	if len(blobs) == 1 && blobs[0].whole {
		file, err := os.Open(archives[0])
		if err != nil {
			return domain.Image{}, fmt.Errorf("open downloaded vm image blob: %w", err)
		}
		decoded, readErr := imageartifact.ReadLayer(file, layer, root)
		readErr = errors.Join(readErr, file.Close())
		return decoded, readErr
	}
	if chunkSize <= 0 {
		return domain.Image{}, fmt.Errorf("downloaded vm image layer has an invalid chunk size")
	}
	diskPath := filepath.Join(root, filepath.FromSlash(layer.Disk.Name))
	if err := os.MkdirAll(filepath.Dir(diskPath), 0o700); err != nil {
		return domain.Image{}, fmt.Errorf("create imported image layer directory: %w", err)
	}
	output, err := os.OpenFile(diskPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- the validated relative layer name is rooted beneath private temporary storage
	if err != nil {
		return domain.Image{}, fmt.Errorf("create reconstructed image layer: %w", err)
	}
	algorithm, err := contentdigest.Algorithm(layer.Disk.ContentDigest)
	if err != nil {
		return domain.Image{}, errors.Join(err, output.Close())
	}
	hasher, err := contentdigest.New(algorithm, layer.Disk.SizeBytes)
	if err != nil {
		return domain.Image{}, errors.Join(err, output.Close())
	}
	sparseOutput := sparsefile.NewWriter(output)
	written := int64(0)
	for index, blob := range blobs {
		if err := ctx.Err(); err != nil {
			return domain.Image{}, errors.Join(err, output.Close())
		}
		if blob.logicalLayer != blobs[0].logicalLayer || blob.part != index || blob.whole {
			return domain.Image{}, errors.Join(fmt.Errorf("downloaded vm image layer blob order is invalid"), output.Close())
		}
		file, err := os.Open(archives[index])
		if err != nil {
			return domain.Image{}, errors.Join(fmt.Errorf("open downloaded vm image part: %w", err), output.Close())
		}
		partWritten, readErr := imageartifact.ReadLayerPart(file, layer, index, blob.payloadSize, io.MultiWriter(sparseOutput, hasher))
		readErr = errors.Join(readErr, file.Close())
		if readErr != nil {
			return domain.Image{}, errors.Join(readErr, output.Close())
		}
		written += partWritten
	}
	writeErr := sparseOutput.Finish()
	if writeErr == nil {
		writeErr = output.Sync()
	}
	writeErr = errors.Join(writeErr, output.Close())
	if writeErr != nil {
		return domain.Image{}, fmt.Errorf("write reconstructed image layer: %w", writeErr)
	}
	if written != layer.Disk.SizeBytes {
		return domain.Image{}, fmt.Errorf("reconstructed image layer is %d bytes; expected %d", written, layer.Disk.SizeBytes)
	}
	digest, err := hasher.Sum()
	if err != nil {
		return domain.Image{}, err
	}
	if digest != layer.Disk.ContentDigest {
		return domain.Image{}, fmt.Errorf("reconstructed image layer digest is %s; expected %s", digest, layer.Disk.ContentDigest)
	}
	return domain.Image{
		Hash: layer.Hash, ParentHash: layer.ParentHash, DiskPath: diskPath,
		Format: layer.Disk.Format, Arch: layer.Hardware.Arch, CPUModel: layer.Hardware.CPUModel,
		CPUs: layer.Hardware.CPUs, MemoryMiB: layer.Hardware.MemoryMiB,
		BootOnceNetwork: layer.Hardware.BootOnceNetwork, SSHUser: layer.SSHUser,
		Probes: layer.Probes, SizeBytes: layer.Disk.SizeBytes,
		VirtualSizeBytes: layer.VirtualSize, ContentDigest: layer.Disk.ContentDigest,
		Managed: true, IdentityVersion: layer.IdentityVersion,
	}, nil
}

func (s Service) pullLegacy(ctx context.Context, image v1.Image, manifest *v1.Manifest, config *v1.ConfigFile, destination string, buildMetadata *buildinput.Metadata) (Metadata, error) {
	vmHash := config.Config.Labels[legacyLabelArtifactHash]
	if config.Config.Labels[legacyLabelArtifactSchema] != LegacyRegistryArtifactSchema || vmHash == "" {
		return Metadata{}, fmt.Errorf("OCI image config does not identify a vm image artifact")
	}
	if len(manifest.Layers) != 1 || manifest.Layers[0].MediaType != types.OCILayer || len(config.RootFS.DiffIDs) != 1 {
		return Metadata{}, fmt.Errorf("legacy OCI image must contain exactly one vm image layer")
	}
	if manifest.Layers[0].Size < 1 || manifest.Layers[0].Size > maximumLegacyLayerSize {
		return Metadata{}, fmt.Errorf("legacy vm image layer size is outside the supported range")
	}
	layers, err := image.Layers()
	if err != nil {
		return Metadata{}, fmt.Errorf("read legacy vm image layer: %w", err)
	}
	if len(layers) != 1 {
		return Metadata{}, fmt.Errorf("read legacy vm image layer: received %d layers; expected 1", len(layers))
	}
	if err := downloadLayer(ctx, layers[0], manifest.Layers[0], config.RootFS.DiffIDs[0], destination); err != nil {
		return Metadata{}, err
	}
	return metadataForPulledImage(image, vmHash, fromOCIArchitecture(config.Architecture), manifest, []int{1}, buildMetadata)
}

func (s Service) pullLegacyBundle(ctx context.Context, image v1.Image, manifest *v1.Manifest, config *v1.ConfigFile, directory string, buildMetadata *buildinput.Metadata) (imageartifact.Bundle, Metadata, error) {
	path := filepath.Join(directory, "legacy.vmi")
	metadata, err := s.pullLegacy(ctx, image, manifest, config, path, buildMetadata)
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, err
	}
	extractionRoot := filepath.Join(directory, "bundle")
	if err := os.MkdirAll(extractionRoot, 0o700); err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("create legacy vm image extraction directory: %w", err)
	}
	file, err := os.Open(path) // #nosec G304 -- path is inside the caller-owned private transfer directory
	if err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("open legacy vm image artifact: %w", err)
	}
	bundle, readErr := imageartifact.ReadBundle(file, extractionRoot)
	if err := errors.Join(readErr, file.Close()); err != nil {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("decode legacy vm image artifact: %w", err)
	}
	if bundle.Image.Hash != metadata.VMHash || bundle.Image.Arch != metadata.Arch {
		return imageartifact.Bundle{}, Metadata{}, fmt.Errorf("legacy vm image artifact does not match its registry metadata")
	}
	bundle.Image.Tag, bundle.Image.Version, bundle.Image.CreatedAt = bundle.Source.Name, bundle.Source.Version, bundle.Source.CreatedAt
	bundle.Layers[len(bundle.Layers)-1] = bundle.Image
	return bundle, metadata, nil
}

func imageFromVMI(ctx context.Context, path, vmHash, architecture string, settings ...compress.Settings) (_ v1.Image, _ func() error, returnErr error) {
	return imageFromVMIWithPolicyContext(ctx, path, vmHash, architecture, productionChunkPolicy(), settings...)
}

func imageFromVMIWithPolicy(path, vmHash, architecture string, policy chunkPolicy) (_ v1.Image, _ func() error, returnErr error) {
	return imageFromVMIWithPolicyContext(context.Background(), path, vmHash, architecture, policy)
}

func imageFromVMIWithPolicyContext(ctx context.Context, path, vmHash, architecture string, policy chunkPolicy, settings ...compress.Settings) (_ v1.Image, _ func() error, returnErr error) {
	temporary, err := os.MkdirTemp(filepath.Dir(path), ".vm-registry-push-")
	if err != nil {
		return nil, func() error { return nil }, fmt.Errorf("create temporary registry layer storage: %w", err)
	}
	cleanup := func() error { return os.RemoveAll(temporary) }
	prepared := false
	defer func() {
		if !prepared {
			returnErr = errors.Join(returnErr, cleanup())
		}
	}()
	file, err := os.Open(path) // #nosec G304 -- path is the explicit caller-selected artifact input path
	if err != nil {
		return nil, cleanup, fmt.Errorf("open vm image artifact: %w", err)
	}
	bundle, readErr := imageartifact.ReadBundle(file, filepath.Join(temporary, "bundle"))
	if closeErr := file.Close(); readErr == nil {
		readErr = closeErr
	} else if closeErr != nil {
		readErr = errors.Join(readErr, closeErr)
	}
	if readErr != nil {
		return nil, cleanup, fmt.Errorf("decode vm image artifact: %w", readErr)
	}
	if bundle.Image.Hash != vmHash || bundle.Image.Arch != architecture {
		return nil, cleanup, fmt.Errorf("vm image artifact does not match requested registry metadata")
	}
	// ReadBundle already verified the private extracted copy.
	image, err := prepareBundle(ctx, bundle, temporary, policy, false, settings...)
	if err != nil {
		return nil, cleanup, err
	}
	prepared = true
	return image, cleanup, nil
}

func imageFromBundle(ctx context.Context, bundle imageartifact.Bundle, temporary string, policy chunkPolicy, settings ...compress.Settings) (v1.Image, error) {
	return prepareBundle(ctx, bundle, temporary, policy, true, settings...)
}

func prepareBundle(ctx context.Context, bundle imageartifact.Bundle, temporary string, policy chunkPolicy, verifyContent bool, settings ...compress.Settings) (v1.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := imageartifact.ValidateBundle(bundle); err != nil {
		return nil, fmt.Errorf("validate registry image chain: %w", err)
	}
	vmHash, architecture := bundle.Image.Hash, bundle.Image.Arch
	layerMetadata, err := imageartifact.DescribeLayers(bundle.Layers)
	if err != nil {
		return nil, err
	}
	chain := registryManifestV3{
		Schema: ArtifactSchema, TopHash: vmHash, ChunkSizeBytes: policy.payloadSize,
		Layers: make([]registryLayerV3, len(layerMetadata)),
	}
	chunkSizes := make([][]int64, len(layerMetadata))
	physicalCount := 0
	for index, layer := range layerMetadata {
		sizes, err := planLayerChunks(layer.Disk.SizeBytes, policy)
		if err != nil {
			return nil, fmt.Errorf("plan registry image layer %q: %w", layer.Hash, err)
		}
		if physicalCount > policy.maximumBlobs-len(sizes) {
			return nil, fmt.Errorf("registry image requires too many physical blobs")
		}
		physicalCount += len(sizes)
		chunkSizes[index] = sizes
		chain.Layers[index] = registryLayerV3{Metadata: layer, BlobCount: len(sizes)}
	}
	encodedChain, err := json.Marshal(chain)
	if err != nil {
		return nil, fmt.Errorf("encode OCI vm image manifest: %w", err)
	}
	if len(encodedChain) > maximumConfigSize/2 {
		return nil, fmt.Errorf("OCI vm image manifest exceeds the supported size")
	}
	plans := make([]physicalLayerPlan, 0, physicalCount)
	physicalIndex := 0
	for logicalIndex, artifact := range bundle.Layers {
		offset := int64(0)
		for part, size := range chunkSizes[logicalIndex] {
			plans = append(plans, physicalLayerPlan{
				artifact: artifact, archive: filepath.Join(temporary, fmt.Sprintf("blob-%06d.tar."+compress.Format, physicalIndex)),
				part: part, offset: offset, size: size, whole: len(chunkSizes[logicalIndex]) == 1,
				verifyContent: verifyContent,
			})
			offset += size
			physicalIndex++
		}
	}
	ociLayers, err := preparePhysicalLayers(ctx, plans, func(ctx context.Context, plan physicalLayerPlan) (v1.Layer, error) {
		return preparePhysicalLayerWithSettings(ctx, plan, settings...)
	})
	if err != nil {
		return nil, err
	}
	if verifyContent {
		if err := verifyPreparedParts(ctx, plans); err != nil {
			return nil, err
		}
	}
	image, err := mutate.AppendLayers(empty.Image, ociLayers...)
	if err != nil {
		return nil, fmt.Errorf("append vm image OCI layers: %w", err)
	}
	config, err := image.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read base OCI config: %w", err)
	}
	config.Architecture = toOCIArchitecture(architecture)
	config.OS = "linux"
	if config.Config.Labels == nil {
		config.Config.Labels = make(map[string]string)
	}
	config.Config.Labels[LabelArtifactHash] = vmHash
	config.Config.Labels[LabelArtifactSchema] = ArtifactSchema
	config.Config.Labels[LabelArtifactManifest] = string(encodedChain)
	if bundle.Image.BuildInput != nil {
		encodedBuildInput, err := json.Marshal(bundle.Image.BuildInput)
		if err != nil {
			return nil, fmt.Errorf("encode image build inputs: %w", err)
		}
		if len(encodedBuildInput) > maximumConfigSize/2 {
			return nil, fmt.Errorf("image build inputs exceed the supported size")
		}
		config.Config.Labels[LabelBuildInput] = string(encodedBuildInput)
	}
	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		return nil, fmt.Errorf("set vm image OCI config: %w", err)
	}
	rawConfig, err := image.RawConfigFile()
	if err != nil {
		return nil, fmt.Errorf("encode vm image OCI config: %w", err)
	}
	if len(rawConfig) > maximumConfigSize {
		return nil, fmt.Errorf("OCI vm image config exceeds the supported size")
	}
	image = mutate.ConfigMediaType(image, types.OCIConfigJSON)
	return mutate.MediaType(image, types.OCIManifestSchema1), nil
}

type physicalLayerPlan struct {
	artifact      domain.Image
	archive       string
	part          int
	offset, size  int64
	whole         bool
	verifyContent bool
}

type preparePhysicalLayerFunc func(context.Context, physicalLayerPlan) (v1.Layer, error)

func preparePhysicalLayers(ctx context.Context, plans []physicalLayerPlan, prepare preparePhysicalLayerFunc) ([]v1.Layer, error) {
	return preparePhysicalLayersWithJobs(ctx, plans, prepare, parallelLayerJobs)
}

func preparePhysicalLayersWithJobs(ctx context.Context, plans []physicalLayerPlan, prepare preparePhysicalLayerFunc, workers int) ([]v1.Layer, error) {
	if len(plans) < 1 || prepare == nil {
		return nil, fmt.Errorf("registry image blob preparation plan is invalid")
	}
	if workers < 1 {
		return nil, fmt.Errorf("registry image blob preparation concurrency must be positive")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	layers := make([]v1.Layer, len(plans))
	jobs := make(chan int, len(plans))
	for index := range plans {
		jobs <- index
	}
	close(jobs)
	group, groupContext := errgroup.WithContext(ctx)
	workers = min(workers, len(plans))
	for range workers {
		group.Go(func() error {
			for {
				if err := groupContext.Err(); err != nil {
					return nil
				}
				index, ok := <-jobs
				if !ok {
					return nil
				}
				layer, err := prepare(groupContext, plans[index])
				if err != nil {
					return err
				}
				layers[index] = layer
			}
		})
	}
	if err := group.Wait(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return layers, nil
}

func preparePhysicalLayer(ctx context.Context, plan physicalLayerPlan) (v1.Layer, error) {
	return preparePhysicalLayerWithSettings(ctx, plan)
}

func preparePhysicalLayerWithSettings(ctx context.Context, plan physicalLayerPlan, settings ...compress.Settings) (v1.Layer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output, err := os.OpenFile(plan.archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- archive is fixed beneath a newly created private temporary directory
	if err != nil {
		return nil, fmt.Errorf("create registry image blob: %w", err)
	}
	var writeErr error
	if plan.whole && plan.verifyContent {
		writeErr = imageartifact.WriteVerifiedLayer(output, plan.artifact, settings...)
	} else if plan.whole {
		writeErr = imageartifact.WriteLayer(output, plan.artifact, settings...)
	} else {
		writeErr = imageartifact.WriteLayerPart(output, plan.artifact, plan.part, plan.offset, plan.size, settings...)
	}
	if writeErr == nil {
		writeErr = output.Sync()
	}
	if closeErr := output.Close(); writeErr == nil {
		writeErr = closeErr
	} else if closeErr != nil {
		writeErr = errors.Join(writeErr, closeErr)
	}
	if writeErr != nil {
		return nil, fmt.Errorf("prepare registry image layer %q blob %d: %w", plan.artifact.Hash, plan.part, writeErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	layer, err := tarball.LayerFromFile(plan.archive, tarball.WithMediaType(types.MediaType(compress.OCILayerMediaType)))
	if err != nil {
		return nil, fmt.Errorf("open registry image layer %q blob %d: %w", plan.artifact.Hash, plan.part, err)
	}
	return layer, nil
}

func downloadLayer(ctx context.Context, layer v1.Layer, descriptor v1.Descriptor, diffID v1.Hash, destination string) (returnErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	compressed, err := layer.Compressed()
	if err != nil {
		return fmt.Errorf("open vm image layer: %w", err)
	}
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- destination is fixed beneath a newly created private temporary directory
	if err != nil {
		return errors.Join(fmt.Errorf("create downloaded vm image layer: %w", err), compressed.Close())
	}
	complete := false
	defer func() {
		if complete {
			return
		}
		if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, fmt.Errorf("remove incomplete downloaded vm image layer: %w", err))
		}
	}()
	written, copyErr := io.Copy(output, compressed)
	if copyErr == nil {
		copyErr = output.Sync()
	}
	if closeErr := output.Close(); copyErr == nil {
		copyErr = closeErr
	} else if closeErr != nil {
		copyErr = errors.Join(copyErr, closeErr)
	}
	if closeErr := compressed.Close(); copyErr == nil {
		copyErr = closeErr
	} else if closeErr != nil {
		copyErr = errors.Join(copyErr, closeErr)
	}
	if copyErr != nil {
		return fmt.Errorf("download vm image layer: %w", copyErr)
	}
	if written != descriptor.Size {
		return fmt.Errorf("downloaded vm image layer is %d bytes; expected %d", written, descriptor.Size)
	}
	downloaded, err := tarball.LayerFromFile(destination, tarball.WithMediaType(descriptor.MediaType))
	if err != nil {
		return fmt.Errorf("inspect downloaded vm image layer: %w", err)
	}
	digest, err := downloaded.Digest()
	if err != nil {
		return fmt.Errorf("calculate downloaded vm image layer digest: %w", err)
	}
	if digest != descriptor.Digest {
		return fmt.Errorf("downloaded vm image layer digest does not match its descriptor")
	}
	observedDiffID, err := downloaded.DiffID()
	if err != nil {
		return fmt.Errorf("calculate downloaded vm image layer diff ID: %w", err)
	}
	if observedDiffID != diffID {
		return fmt.Errorf("downloaded vm image layer diff ID does not match its config")
	}
	complete = true
	return nil
}

func metadataForImage(image v1.Image, vmHash, architecture string) (Metadata, error) {
	digest, err := image.Digest()
	if err != nil {
		return Metadata{}, err
	}
	manifest, err := image.Manifest()
	if err != nil {
		return Metadata{}, fmt.Errorf("read generated OCI manifest: %w", err)
	}
	if len(manifest.Layers) == 0 {
		return Metadata{}, fmt.Errorf("read generated OCI manifest: no image layers")
	}
	config, err := image.ConfigFile()
	if err != nil {
		return Metadata{}, fmt.Errorf("read generated OCI config: %w", err)
	}
	var counts []int
	var topHash string
	switch config.Config.Labels[LabelArtifactSchema] {
	case ArtifactSchema:
		var chain registryManifestV3
		if err := decodeRegistryManifest(config.Config.Labels[LabelArtifactManifest], &chain); err != nil {
			return Metadata{}, err
		}
		normalized, err := normalizeV3(chain)
		if err != nil {
			return Metadata{}, err
		}
		counts = normalized.blobCounts
		topHash = normalized.topHash
	case RegistryV2ArtifactSchema:
		var chain registryManifestV2
		if err := decodeRegistryManifest(config.Config.Labels[LabelArtifactManifest], &chain); err != nil {
			return Metadata{}, err
		}
		normalized, err := normalizeV2(chain)
		if err != nil {
			return Metadata{}, err
		}
		counts = normalized.blobCounts
		topHash = normalized.topHash
	default:
		counts = []int{1}
	}
	if topHash != "" && topHash != vmHash {
		return Metadata{}, fmt.Errorf("OCI vm image manifest does not match its config")
	}
	buildMetadata, err := buildInputFromConfig(config)
	if err != nil {
		return Metadata{}, err
	}
	return metadataForManifest(vmHash, architecture, digest.String(), manifest, counts, buildMetadata)
}

func metadataForPulledImage(image v1.Image, vmHash, architecture string, manifest *v1.Manifest, blobCounts []int, buildMetadata *buildinput.Metadata) (Metadata, error) {
	digest, err := image.Digest()
	if err != nil {
		return Metadata{}, fmt.Errorf("calculate pulled manifest digest: %w", err)
	}
	return metadataForManifest(vmHash, architecture, digest.String(), manifest, blobCounts, buildMetadata)
}

func metadataForManifest(vmHash, architecture, digest string, manifest *v1.Manifest, blobCounts []int, buildMetadata *buildinput.Metadata) (Metadata, error) {
	metadata := Metadata{VMHash: vmHash, Arch: architecture, ManifestDigest: digest, BuildInput: buildMetadata}
	physicalIndex := 0
	for logicalIndex, count := range blobCounts {
		if count < 1 || physicalIndex > len(manifest.Layers)-count {
			return Metadata{}, fmt.Errorf("OCI metadata blob counts do not match its manifest")
		}
		for part := range count {
			layer := manifest.Layers[physicalIndex]
			metadata.Blobs = append(metadata.Blobs, BlobMetadata{
				Digest: layer.Digest.String(), Size: layer.Size,
				LogicalLayer: logicalIndex, Part: part,
			})
			physicalIndex++
		}
	}
	if physicalIndex != len(manifest.Layers) {
		return Metadata{}, fmt.Errorf("OCI metadata blob counts do not match its manifest")
	}
	return metadata, nil
}

func buildInputFromConfig(config *v1.ConfigFile) (*buildinput.Metadata, error) {
	encoded := config.Config.Labels[LabelBuildInput]
	if encoded == "" {
		return nil, nil
	}
	if len(encoded) > maximumConfigSize/2 {
		return nil, fmt.Errorf("OCI image build inputs exceed the supported size")
	}
	var metadata buildinput.Metadata
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&metadata); err != nil {
		return nil, fmt.Errorf("decode OCI image build inputs: %w", err)
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return nil, fmt.Errorf("decode OCI image build inputs: trailing JSON value")
	}
	if err := buildinput.Validate(metadata); err != nil {
		return nil, fmt.Errorf("validate OCI image build inputs: %w", err)
	}
	return &metadata, nil
}

func (s Service) options(ctx context.Context) []remote.Option {
	options := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(s.Keychain), remote.WithJobs(parallelLayerJobs)}
	if s.Keychain == nil {
		options = []remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous), remote.WithJobs(parallelLayerJobs)}
	}
	if s.Transport != nil {
		options = append(options, remote.WithTransport(s.Transport))
	}
	return options
}

func isStatus(err error, status int) bool {
	var transportError *transport.Error
	return errors.As(err, &transportError) && transportError.StatusCode == status
}

func hasRegistryErrorCode(err error, codes ...transport.ErrorCode) bool {
	var transportError *transport.Error
	if !errors.As(err, &transportError) {
		return false
	}
	for _, registryError := range transportError.Errors {
		for _, code := range codes {
			if registryError.Code == code {
				return true
			}
		}
	}
	return false
}

func IsUnauthorized(err error) bool {
	return isStatus(err, http.StatusUnauthorized) || isStatus(err, http.StatusForbidden) ||
		hasRegistryErrorCode(err, transport.UnauthorizedErrorCode, transport.DeniedErrorCode)
}
func IsNotFound(err error) bool {
	return isStatus(err, http.StatusNotFound) ||
		hasRegistryErrorCode(err, transport.NameUnknownErrorCode, transport.ManifestUnknownErrorCode)
}

func toOCIArchitecture(architecture string) string {
	if architecture == "x86_64" {
		return "amd64"
	}
	return architecture
}

func fromOCIArchitecture(architecture string) string {
	if architecture == "amd64" {
		return "x86_64"
	}
	return architecture
}
