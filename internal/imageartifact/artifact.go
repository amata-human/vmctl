// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package imageartifact

import (
	"archive/tar"
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/sparsefile"
)

const (
	LegacySchema            = "vm.image/v1"
	Schema                  = "vm.image/v2"
	LegacyIdentityVersion   = 2
	LayeredIdentityVersion  = 3
	CPUModelIdentityVersion = 4
	IdentityVersion         = 5
	manifestName            = "manifest.json"
	maxManifestSize         = 1 << 20
	maxArchiveTrailerSize   = 1 << 20
	maxDiskSize             = int64(16 << 40) // 16 TiB
	maxLayerCount           = 128
)

type Source struct {
	Name       string               `json:"name"`
	Version    int64                `json:"version"`
	CreatedAt  time.Time            `json:"createdAt"`
	BuildInput *buildinput.Metadata `json:"buildInput,omitempty"`
}

type Disk struct {
	Name          string `json:"name"`
	Format        string `json:"format"`
	SizeBytes     int64  `json:"sizeBytes"`
	ContentDigest string `json:"contentDigest"`
}

type Hardware struct {
	Arch            string `json:"arch"`
	CPUModel        string `json:"cpuModel,omitempty"`
	CPUs            int    `json:"cpus"`
	MemoryMiB       int    `json:"memoryMiB"`
	BootOnceNetwork bool   `json:"bootOnceNetwork"`
}

// Manifest is the legacy single-disk vm.image/v1 envelope. It remains public
// so older artifacts can be decoded and compatibility tests can construct
// exact v1 input.
type Manifest struct {
	Schema          string                    `json:"schema"`
	IdentityVersion int                       `json:"identityVersion"`
	Hash            string                    `json:"hash"`
	Source          Source                    `json:"source"`
	Disk            Disk                      `json:"disk"`
	Hardware        Hardware                  `json:"hardware"`
	SSHUser         string                    `json:"sshUser,omitempty"`
	Probes          *domain.ProbeRegistration `json:"probes,omitempty"`
}

// Layer is portable functional metadata for one immutable QCOW artifact. Name
// is an archive-relative path and never contains a local state or user path.
type Layer struct {
	IdentityVersion int                       `json:"identityVersion"`
	Hash            string                    `json:"hash"`
	ParentHash      string                    `json:"parentHash,omitempty"`
	VirtualSize     int64                     `json:"virtualSizeBytes"`
	Disk            Disk                      `json:"disk"`
	Hardware        Hardware                  `json:"hardware"`
	SSHUser         string                    `json:"sshUser,omitempty"`
	Probes          *domain.ProbeRegistration `json:"probes,omitempty"`
}

type BundleManifest struct {
	Schema  string  `json:"schema"`
	TopHash string  `json:"topHash"`
	Source  Source  `json:"source"`
	Layers  []Layer `json:"layers"`
}

type Bundle struct {
	Image  domain.Image
	Source Source
	Layers []domain.Image
}

// ValidateBundle applies portable metadata validation to an unpacked bundle.
// It does not read disk contents; extraction and publication own that check.
func ValidateBundle(bundle Bundle) error {
	layers, err := DescribeLayers(bundle.Layers)
	if err != nil {
		return err
	}
	calculated, err := Hash(bundle.Image)
	if err != nil {
		return err
	}
	if calculated != bundle.Image.Hash {
		return fmt.Errorf("selected image identity hash is %s; expected %s", calculated, bundle.Image.Hash)
	}
	if !reflect.DeepEqual(bundle.Image.BuildInput, bundle.Source.BuildInput) {
		return fmt.Errorf("selected image build inputs do not match source provenance")
	}
	return validateBundleManifest(BundleManifest{
		Schema: Schema, TopHash: bundle.Image.Hash, Source: bundle.Source, Layers: layers,
	})
}

type identity struct {
	Version         int                       `json:"version"`
	ContentDigest   string                    `json:"contentDigest"`
	Format          string                    `json:"format"`
	Arch            string                    `json:"arch"`
	CPUs            int                       `json:"cpus"`
	MemoryMiB       int                       `json:"memoryMiB"`
	BootOnceNetwork bool                      `json:"bootOnceNetwork"`
	SSHUser         string                    `json:"sshUser,omitempty"`
	Probes          *domain.ProbeRegistration `json:"probes,omitempty"`
}

type layeredIdentityV3 struct {
	Version          int                       `json:"version"`
	ContentDigest    string                    `json:"contentDigest"`
	ParentHash       string                    `json:"parentHash,omitempty"`
	VirtualSizeBytes int64                     `json:"virtualSizeBytes"`
	Format           string                    `json:"format"`
	Arch             string                    `json:"arch"`
	CPUs             int                       `json:"cpus"`
	MemoryMiB        int                       `json:"memoryMiB"`
	BootOnceNetwork  bool                      `json:"bootOnceNetwork"`
	SSHUser          string                    `json:"sshUser,omitempty"`
	Probes           *domain.ProbeRegistration `json:"probes,omitempty"`
}

type layeredIdentity struct {
	Version          int                       `json:"version"`
	ContentDigest    string                    `json:"contentDigest"`
	ParentHash       string                    `json:"parentHash,omitempty"`
	VirtualSizeBytes int64                     `json:"virtualSizeBytes"`
	Format           string                    `json:"format"`
	Arch             string                    `json:"arch"`
	CPUModel         string                    `json:"cpuModel,omitempty"`
	CPUs             int                       `json:"cpus"`
	MemoryMiB        int                       `json:"memoryMiB"`
	BootOnceNetwork  bool                      `json:"bootOnceNetwork"`
	SSHUser          string                    `json:"sshUser,omitempty"`
	Probes           *domain.ProbeRegistration `json:"probes,omitempty"`
}

// ContentAlgorithm selects the disk digest for an image identity version.
// Legacy local version 1 remains verifiable but is not a portable envelope.
func ContentAlgorithm(version int) (string, error) {
	switch version {
	case 0, IdentityVersion:
		return contentdigest.Nonzero, nil
	case 1, LegacyIdentityVersion, LayeredIdentityVersion, CPUModelIdentityVersion:
		return contentdigest.SHA256, nil
	default:
		return "", fmt.Errorf("unsupported image identity version %d", version)
	}
}

func Hash(image domain.Image) (string, error) {
	if image.IdentityVersion != 0 && image.IdentityVersion < CPUModelIdentityVersion && image.CPUModel != "" {
		return "", fmt.Errorf("image identity version %d does not support a CPU model", image.IdentityVersion)
	}
	var value any
	switch image.IdentityVersion {
	case 0, CPUModelIdentityVersion, IdentityVersion:
		version := image.IdentityVersion
		if version == 0 {
			version = IdentityVersion
		}
		value = layeredIdentity{
			Version: version, ContentDigest: image.ContentDigest,
			ParentHash: image.ParentHash, VirtualSizeBytes: image.VirtualSizeBytes,
			Format: image.Format, Arch: image.Arch, CPUModel: image.CPUModel, CPUs: image.CPUs,
			MemoryMiB: image.MemoryMiB, BootOnceNetwork: image.BootOnceNetwork,
			SSHUser: image.SSHUser, Probes: image.Probes,
		}
	case LayeredIdentityVersion:
		value = layeredIdentityV3{
			Version: LayeredIdentityVersion, ContentDigest: image.ContentDigest,
			ParentHash: image.ParentHash, VirtualSizeBytes: image.VirtualSizeBytes,
			Format: image.Format, Arch: image.Arch, CPUs: image.CPUs,
			MemoryMiB: image.MemoryMiB, BootOnceNetwork: image.BootOnceNetwork,
			SSHUser: image.SSHUser, Probes: image.Probes,
		}
	case LegacyIdentityVersion:
		value = identity{
			Version: LegacyIdentityVersion, ContentDigest: image.ContentDigest,
			Format: image.Format, Arch: image.Arch, CPUs: image.CPUs,
			MemoryMiB: image.MemoryMiB, BootOnceNetwork: image.BootOnceNetwork,
			SSHUser: image.SSHUser, Probes: image.Probes,
		}
	default:
		return "", fmt.Errorf("unsupported image identity version %d", image.IdentityVersion)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode image identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func DescribeLayers(chain []domain.Image) ([]Layer, error) {
	if len(chain) < 1 || len(chain) > maxLayerCount {
		return nil, fmt.Errorf("image layer count is outside the supported range")
	}
	layers := make([]Layer, len(chain))
	for index, image := range chain {
		layers[index] = Layer{
			IdentityVersion: image.IdentityVersion, Hash: image.Hash,
			ParentHash: image.ParentHash, VirtualSize: image.VirtualSizeBytes,
			Disk: Disk{
				Name: layerName(image), Format: image.Format,
				SizeBytes: image.SizeBytes, ContentDigest: image.ContentDigest,
			},
			Hardware: Hardware{
				Arch: image.Arch, CPUModel: image.CPUModel, CPUs: image.CPUs, MemoryMiB: image.MemoryMiB,
				BootOnceNetwork: image.BootOnceNetwork,
			},
			SSHUser: image.SSHUser, Probes: image.Probes,
		}
	}
	if err := ValidateLayers(layers, chain[len(chain)-1].Hash); err != nil {
		return nil, err
	}
	return layers, nil
}

func ValidateLayers(layers []Layer, topHash string) error {
	if len(layers) < 1 || len(layers) > maxLayerCount {
		return fmt.Errorf("image layer count is outside the supported range")
	}
	if layers[len(layers)-1].Hash != topHash {
		return fmt.Errorf("image top hash does not match its final layer")
	}
	for index, layer := range layers {
		if valid, err := validDigest(layer.Hash); err != nil || !valid {
			return fmt.Errorf("image layer contains an invalid SHA-256 hash")
		}
		algorithm, err := contentdigest.Algorithm(layer.Disk.ContentDigest)
		if err != nil {
			return fmt.Errorf("image layer contains an invalid disk digest: %w", err)
		}
		expected, err := ContentAlgorithm(layer.IdentityVersion)
		if err != nil {
			return err
		}
		if algorithm != expected {
			return fmt.Errorf("image identity version %d requires %s content digests", layer.IdentityVersion, expected)
		}
		if layer.IdentityVersion != LegacyIdentityVersion && layer.IdentityVersion != LayeredIdentityVersion && layer.IdentityVersion != CPUModelIdentityVersion && layer.IdentityVersion != IdentityVersion {
			return fmt.Errorf("unsupported image identity version %d", layer.IdentityVersion)
		}
		if layer.IdentityVersion < CPUModelIdentityVersion && layer.Hardware.CPUModel != "" {
			return fmt.Errorf("image identity version %d does not support a CPU model", layer.IdentityVersion)
		}
		if layer.Disk.Name != layerArchiveName(layer.Hash, layer.Disk.Format) || layer.Disk.SizeBytes < 0 || layer.Disk.SizeBytes > maxDiskSize {
			return fmt.Errorf("image layer contains an invalid disk description")
		}
		if layer.VirtualSize < 0 {
			return fmt.Errorf("image layer contains an invalid virtual disk size")
		}
		if layer.Hardware.Arch == "" || layer.Hardware.CPUs < 0 || layer.Hardware.MemoryMiB < 0 {
			return fmt.Errorf("image layer contains invalid hardware defaults")
		}
		if index == 0 {
			if layer.ParentHash != "" {
				return fmt.Errorf("image root layer unexpectedly references a parent")
			}
		} else {
			parent := layers[index-1]
			if layer.ParentHash != parent.Hash {
				return fmt.Errorf("image layer parent does not match the preceding layer")
			}
			if layer.Hardware.CPUModel == "" && parent.Hardware.CPUModel != "" {
				return fmt.Errorf("child image layer does not inherit its parent CPU model")
			}
			if layer.Disk.Format != "qcow2" || parent.Disk.Format != "qcow2" {
				return fmt.Errorf("dependent image layers must use qcow2")
			}
			if layer.Hardware.Arch != parent.Hardware.Arch {
				return fmt.Errorf("image layer architecture does not match its parent")
			}
			if layer.VirtualSize < parent.VirtualSize {
				return fmt.Errorf("child image layer cannot shrink its parent disk")
			}
		}
		image := imageFromLayer(layer, "")
		calculated, err := Hash(image)
		if err != nil {
			return err
		}
		if calculated != layer.Hash {
			return fmt.Errorf("image layer identity hash is %s; expected %s", calculated, layer.Hash)
		}
	}
	return nil
}

func Write(output io.Writer, image domain.Image, supplied ...[]domain.Image) error {
	return WriteWithSettings(output, image, compress.Default(), supplied...)
}

func WriteWithSettings(output io.Writer, image domain.Image, settings compress.Settings, supplied ...[]domain.Image) (returnErr error) {
	chain := []domain.Image{image}
	if len(supplied) > 1 {
		return fmt.Errorf("image export accepts at most one layer chain")
	}
	if len(supplied) == 1 {
		chain = supplied[0]
	}
	layers, err := DescribeLayers(chain)
	if err != nil {
		return err
	}
	if layers[len(layers)-1].Hash != image.Hash {
		return fmt.Errorf("selected image does not match the exported layer chain")
	}
	manifest := BundleManifest{
		Schema: Schema, TopHash: image.Hash,
		Source: Source{Name: image.Tag, Version: image.Version, CreatedAt: image.CreatedAt.UTC(), BuildInput: image.BuildInput},
		Layers: layers,
	}
	if err := validateBundleManifest(manifest); err != nil {
		return err
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("encode image manifest: %w", err)
	}
	if len(encoded) > maxManifestSize {
		return fmt.Errorf("image manifest exceeds %d bytes", maxManifestSize)
	}
	gz, err := compress.NewWriter(output, settings)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	twClosed, gzClosed := false, false
	defer func() {
		if !twClosed {
			returnErr = errors.Join(returnErr, tw.Close())
		}
		if !gzClosed {
			returnErr = errors.Join(returnErr, gz.Close())
		}
	}()
	if err := writeEntry(tw, manifestName, int64(len(encoded)), strings.NewReader(string(encoded))); err != nil {
		return err
	}
	for index, artifact := range chain {
		file, err := os.Open(artifact.DiskPath)
		if err != nil {
			return fmt.Errorf("open image layer %q: %w", artifact.Hash, err)
		}
		info, statErr := file.Stat()
		if statErr != nil {
			return diagnosticClose(fmt.Errorf("inspect image layer %q: %w", artifact.Hash, statErr), file)
		}
		if !info.Mode().IsRegular() || info.Size() != layers[index].Disk.SizeBytes {
			return diagnosticClose(fmt.Errorf("image layer %q does not match its manifest size", artifact.Hash), file)
		}
		writeErr := writeEntry(tw, layers[index].Disk.Name, info.Size(), file)
		if closeErr := file.Close(); writeErr == nil {
			writeErr = closeErr
		} else if closeErr != nil {
			writeErr = errors.Join(writeErr, closeErr)
		}
		if writeErr != nil {
			return fmt.Errorf("write image layer %q: %w", artifact.Hash, writeErr)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("finish image archive: %w", err)
	}
	twClosed = true
	if err := gz.Close(); err != nil {
		return fmt.Errorf("finish compressed image archive: %w", err)
	}
	gzClosed = true
	return nil
}

// WriteLayer writes one deterministic OCI-compatible zstd/tar layer. The
// chain manifest travels separately in the OCI config, allowing registries to
// de-duplicate and transfer QCOW layers independently.
func WriteLayer(output io.Writer, image domain.Image, settings ...compress.Settings) (returnErr error) {
	return writeLayer(output, image, false, settings...)
}

// WriteVerifiedLayer verifies the bytes as they enter the archive, avoiding a
// second disk read or an intermediate VMI when publishing immutable images.
func WriteVerifiedLayer(output io.Writer, image domain.Image, settings ...compress.Settings) error {
	return writeLayer(output, image, true, settings...)
}

func writeLayer(output io.Writer, image domain.Image, verify bool, settings ...compress.Settings) (returnErr error) {
	file, err := os.Open(image.DiskPath)
	if err != nil {
		return fmt.Errorf("open image layer %q: %w", image.Hash, err)
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect image layer %q: %w", image.Hash, err)
	}
	if !info.Mode().IsRegular() || info.Size() != image.SizeBytes {
		return fmt.Errorf("image layer %q does not match its recorded size", image.Hash)
	}
	gz, err := compress.NewWriter(output, settings...)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	twClosed, gzClosed := false, false
	defer func() {
		if !twClosed {
			returnErr = errors.Join(returnErr, tw.Close())
		}
		if !gzClosed {
			returnErr = errors.Join(returnErr, gz.Close())
		}
	}()
	var input io.Reader = file
	var hasher *contentdigest.Writer
	if verify {
		algorithm, err := contentdigest.Algorithm(image.ContentDigest)
		if err != nil {
			return err
		}
		hasher, err = contentdigest.New(algorithm, info.Size())
		if err != nil {
			return err
		}
		input = io.TeeReader(file, hasher)
	}
	if err := writeEntry(tw, layerName(image), info.Size(), input); err != nil {
		return err
	}
	if verify {
		digest, err := hasher.Sum()
		if err != nil {
			return err
		}
		if digest != image.ContentDigest {
			return fmt.Errorf("image layer digest is %s; expected %s", digest, image.ContentDigest)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("finish image layer archive: %w", err)
	}
	twClosed = true
	if err := gz.Close(); err != nil {
		return fmt.Errorf("finish compressed image layer: %w", err)
	}
	gzClosed = true
	return nil
}

// WriteLayerPart writes one deterministic OCI-compatible zstd/tar layer for a
// contiguous byte range of an image disk. Part archives are registry transport
// objects only; the local image artifact continues to contain the complete
// logical disk.
func WriteLayerPart(output io.Writer, image domain.Image, part int, offset, size int64, settings ...compress.Settings) (returnErr error) {
	if part < 0 || part > 999999 || offset < 0 || size <= 0 || offset > image.SizeBytes || size > image.SizeBytes-offset {
		return fmt.Errorf("image layer part range is invalid")
	}
	file, err := os.Open(image.DiskPath)
	if err != nil {
		return fmt.Errorf("open image layer %q: %w", image.Hash, err)
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect image layer %q: %w", image.Hash, err)
	}
	if !info.Mode().IsRegular() || info.Size() != image.SizeBytes {
		return fmt.Errorf("image layer %q does not match its recorded size", image.Hash)
	}
	gz, err := compress.NewWriter(output, settings...)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	twClosed, gzClosed := false, false
	defer func() {
		if !twClosed {
			returnErr = errors.Join(returnErr, tw.Close())
		}
		if !gzClosed {
			returnErr = errors.Join(returnErr, gz.Close())
		}
	}()
	section := io.NewSectionReader(file, offset, size)
	if err := writeEntry(tw, layerPartName(image.Hash, part), size, section); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("finish image layer part archive: %w", err)
	}
	twClosed = true
	if err := gz.Close(); err != nil {
		return fmt.Errorf("finish compressed image layer part: %w", err)
	}
	gzClosed = true
	return nil
}

// ReadLayer verifies one independently downloaded OCI layer and extracts it
// into the same relative layout used by a complete image bundle.
func ReadLayer(input io.Reader, layer Layer, root string) (_ domain.Image, returnErr error) {
	buffered := bufio.NewReader(input)
	gz, err := compress.NewReader(buffered, "")
	if err != nil {
		return domain.Image{}, fmt.Errorf("open compressed image layer: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, gz.Close())
		}
	}()
	tw := tar.NewReader(gz)
	header, err := tw.Next()
	if err != nil {
		return domain.Image{}, fmt.Errorf("read image layer header: %w", err)
	}
	if header.Name != layer.Disk.Name || !header.FileInfo().Mode().IsRegular() || header.Size != layer.Disk.SizeBytes {
		return domain.Image{}, fmt.Errorf("image layer entry does not match its manifest")
	}
	diskPath := filepath.Join(root, filepath.FromSlash(layer.Disk.Name))
	if err := os.MkdirAll(filepath.Dir(diskPath), 0o700); err != nil {
		return domain.Image{}, fmt.Errorf("create imported image layer directory: %w", err)
	}
	if err := extractDisk(tw, diskPath, layer.Disk); err != nil {
		return domain.Image{}, err
	}
	if extra, err := tw.Next(); err != io.EOF {
		if err != nil {
			return domain.Image{}, fmt.Errorf("finish image layer archive: %w", err)
		}
		return domain.Image{}, fmt.Errorf("image layer archive contains unexpected entry %q", extra.Name)
	}
	if err := drainCompressedTrailer(gz); err != nil {
		return domain.Image{}, fmt.Errorf("finish compressed image layer: %w", err)
	}
	if err := gz.Close(); err != nil {
		return domain.Image{}, fmt.Errorf("close compressed image layer: %w", err)
	}
	closed = true
	if _, err := buffered.ReadByte(); err != io.EOF {
		if err != nil {
			return domain.Image{}, fmt.Errorf("inspect image layer trailer: %w", err)
		}
		return domain.Image{}, fmt.Errorf("image layer archive contains trailing data")
	}
	return imageFromLayer(layer, diskPath), nil
}

// ReadLayerPart verifies one independently downloaded part archive and appends
// its payload to output. The caller owns ordered reconstruction and verifies
// the complete logical disk size and content digest.
func ReadLayerPart(input io.Reader, layer Layer, part int, size int64, output io.Writer) (_ int64, returnErr error) {
	if part < 0 || part > 999999 || size <= 0 {
		return 0, fmt.Errorf("image layer part description is invalid")
	}
	buffered := bufio.NewReader(input)
	gz, err := compress.NewReader(buffered, "")
	if err != nil {
		return 0, fmt.Errorf("open compressed image layer part: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, gz.Close())
		}
	}()
	tw := tar.NewReader(gz)
	header, err := tw.Next()
	if err != nil {
		return 0, fmt.Errorf("read image layer part header: %w", err)
	}
	if header.Name != layerPartName(layer.Hash, part) || !header.FileInfo().Mode().IsRegular() || header.Size != size {
		return 0, fmt.Errorf("image layer part entry does not match its manifest")
	}
	written, err := io.CopyN(output, tw, size)
	if err != nil {
		return written, fmt.Errorf("read image layer part payload: %w", err)
	}
	if written != size {
		return written, fmt.Errorf("image layer part payload is %d bytes; expected %d", written, size)
	}
	if extra, err := tw.Next(); err != io.EOF {
		if err != nil {
			return written, fmt.Errorf("finish image layer part archive: %w", err)
		}
		return written, fmt.Errorf("image layer part archive contains unexpected entry %q", extra.Name)
	}
	if err := drainCompressedTrailer(gz); err != nil {
		return written, fmt.Errorf("finish compressed image layer part: %w", err)
	}
	if err := gz.Close(); err != nil {
		return written, fmt.Errorf("close compressed image layer part: %w", err)
	}
	closed = true
	if _, err := buffered.ReadByte(); err != io.EOF {
		if err != nil {
			return written, fmt.Errorf("inspect image layer part trailer: %w", err)
		}
		return written, fmt.Errorf("image layer part archive contains trailing data")
	}
	return written, nil
}

func Read(input io.Reader, diskPath string) (_ domain.Image, _ Source, returnErr error) {
	root, err := os.MkdirTemp(filepath.Dir(diskPath), ".vm-image-read-")
	if err != nil {
		return domain.Image{}, Source{}, fmt.Errorf("create image extraction directory: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, os.RemoveAll(root)) }()
	bundle, err := ReadBundle(input, root)
	if err != nil {
		return domain.Image{}, Source{}, err
	}
	if len(bundle.Layers) != 1 {
		return domain.Image{}, Source{}, fmt.Errorf("single-disk reader cannot import %d image layers", len(bundle.Layers))
	}
	if err := os.Rename(bundle.Image.DiskPath, diskPath); err != nil {
		return domain.Image{}, Source{}, fmt.Errorf("publish imported image disk: %w", err)
	}
	bundle.Image.DiskPath = diskPath
	return bundle.Image, bundle.Source, nil
}

func ReadBundle(input io.Reader, root string) (_ Bundle, returnErr error) {
	buffered := bufio.NewReader(input)
	gz, err := compress.NewReader(buffered, "")
	if err != nil {
		return Bundle{}, fmt.Errorf("open compressed image archive: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, gz.Close())
		}
	}()
	tw := tar.NewReader(gz)
	header, err := tw.Next()
	if err != nil {
		return Bundle{}, fmt.Errorf("read image manifest header: %w", err)
	}
	if header.Name != manifestName || !header.FileInfo().Mode().IsRegular() || header.Size < 1 || header.Size > maxManifestSize {
		return Bundle{}, fmt.Errorf("image archive must begin with a bounded regular %s", manifestName)
	}
	data, err := io.ReadAll(io.LimitReader(tw, maxManifestSize+1))
	if err != nil {
		return Bundle{}, fmt.Errorf("read image manifest: %w", err)
	}
	var envelope struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return Bundle{}, fmt.Errorf("decode image manifest: %w", err)
	}
	var bundle Bundle
	switch envelope.Schema {
	case LegacySchema:
		bundle, err = readLegacyBundle(tw, data, root)
	case Schema:
		bundle, err = readLayeredBundle(tw, data, root)
	default:
		err = fmt.Errorf("unsupported image artifact schema %q", envelope.Schema)
	}
	if err != nil {
		return Bundle{}, err
	}
	if err := drainCompressedTrailer(gz); err != nil {
		return Bundle{}, fmt.Errorf("finish compressed image archive: %w", err)
	}
	if err := gz.Close(); err != nil {
		return Bundle{}, fmt.Errorf("close compressed image archive: %w", err)
	}
	closed = true
	if _, err := buffered.ReadByte(); err != io.EOF {
		if err != nil {
			return Bundle{}, fmt.Errorf("inspect image archive trailer: %w", err)
		}
		return Bundle{}, fmt.Errorf("image archive contains trailing data")
	}
	return bundle, nil
}

func drainCompressedTrailer(gz io.Reader) error {
	written, err := io.CopyN(io.Discard, gz, maxArchiveTrailerSize+1)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("archive checksum or trailing data is invalid: %w", err)
	}
	if written > maxArchiveTrailerSize {
		return fmt.Errorf("archive contains more than %d bytes after the tar trailer", maxArchiveTrailerSize)
	}
	return nil
}

func readLayeredBundle(tw *tar.Reader, data []byte, root string) (Bundle, error) {
	var manifest BundleManifest
	if err := strictJSON(data, &manifest); err != nil {
		return Bundle{}, fmt.Errorf("decode image manifest: %w", err)
	}
	if err := validateBundleManifest(manifest); err != nil {
		return Bundle{}, err
	}
	chain := make([]domain.Image, len(manifest.Layers))
	for index, layer := range manifest.Layers {
		header, err := tw.Next()
		if err != nil {
			return Bundle{}, fmt.Errorf("read image layer %q header: %w", layer.Hash, err)
		}
		if header.Name != layer.Disk.Name || !header.FileInfo().Mode().IsRegular() || header.Size != layer.Disk.SizeBytes {
			return Bundle{}, fmt.Errorf("image layer %q entry does not match its manifest", layer.Hash)
		}
		diskPath := filepath.Join(root, filepath.FromSlash(layer.Disk.Name))
		if err := os.MkdirAll(filepath.Dir(diskPath), 0o700); err != nil {
			return Bundle{}, fmt.Errorf("create imported image layer directory: %w", err)
		}
		if err := extractDisk(tw, diskPath, layer.Disk); err != nil {
			return Bundle{}, err
		}
		chain[index] = imageFromLayer(layer, diskPath)
	}
	if extra, err := tw.Next(); err != io.EOF {
		if err != nil {
			return Bundle{}, fmt.Errorf("finish image archive: %w", err)
		}
		return Bundle{}, fmt.Errorf("image archive contains unexpected entry %q", extra.Name)
	}
	chain[len(chain)-1].BuildInput = manifest.Source.BuildInput
	return Bundle{Image: chain[len(chain)-1], Source: manifest.Source, Layers: chain}, nil
}

func readLegacyBundle(tw *tar.Reader, data []byte, root string) (Bundle, error) {
	var manifest Manifest
	if err := strictJSON(data, &manifest); err != nil {
		return Bundle{}, fmt.Errorf("decode image manifest: %w", err)
	}
	if err := validateLegacyManifest(manifest); err != nil {
		return Bundle{}, err
	}
	header, err := tw.Next()
	if err != nil {
		return Bundle{}, fmt.Errorf("read image disk header: %w", err)
	}
	if header.Name != manifest.Disk.Name || !header.FileInfo().Mode().IsRegular() || header.Size != manifest.Disk.SizeBytes {
		return Bundle{}, fmt.Errorf("image disk entry does not match its manifest")
	}
	diskPath := filepath.Join(root, "disk.import")
	if err := extractDisk(tw, diskPath, manifest.Disk); err != nil {
		return Bundle{}, err
	}
	if extra, err := tw.Next(); err != io.EOF {
		if err != nil {
			return Bundle{}, fmt.Errorf("finish image archive: %w", err)
		}
		return Bundle{}, fmt.Errorf("image archive contains unexpected entry %q", extra.Name)
	}
	image := domain.Image{
		Hash: manifest.Hash, DiskPath: diskPath, Format: manifest.Disk.Format,
		Arch: manifest.Hardware.Arch, CPUModel: manifest.Hardware.CPUModel, CPUs: manifest.Hardware.CPUs,
		MemoryMiB: manifest.Hardware.MemoryMiB, BootOnceNetwork: manifest.Hardware.BootOnceNetwork,
		SSHUser: manifest.SSHUser, Probes: manifest.Probes, SizeBytes: manifest.Disk.SizeBytes,
		ContentDigest: manifest.Disk.ContentDigest, Managed: true, IdentityVersion: manifest.IdentityVersion,
		BuildInput: manifest.Source.BuildInput,
	}
	calculated, err := Hash(image)
	if err != nil {
		return Bundle{}, err
	}
	if calculated != manifest.Hash {
		return Bundle{}, fmt.Errorf("image identity hash is %s; expected %s", calculated, manifest.Hash)
	}
	return Bundle{Image: image, Source: manifest.Source, Layers: []domain.Image{image}}, nil
}

func extractDisk(input io.Reader, diskPath string, disk Disk) error {
	algorithm, err := contentdigest.Algorithm(disk.ContentDigest)
	if err != nil {
		return err
	}
	hasher, err := contentdigest.New(algorithm, disk.SizeBytes)
	if err != nil {
		return err
	}
	destination, err := os.OpenFile(diskPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- diskPath is fixed beneath the caller-provided private extraction root
	if err != nil {
		return fmt.Errorf("create imported image disk: %w", err)
	}
	sparseDestination := sparsefile.NewWriter(destination)
	written, copyErr := io.Copy(io.MultiWriter(sparseDestination, hasher), input)
	if copyErr == nil {
		copyErr = sparseDestination.Finish()
	}
	if copyErr == nil {
		copyErr = destination.Sync()
	}
	if closeErr := destination.Close(); copyErr == nil {
		copyErr = closeErr
	} else if closeErr != nil {
		copyErr = errors.Join(copyErr, closeErr)
	}
	if copyErr != nil {
		return fmt.Errorf("write imported image disk: %w", copyErr)
	}
	if written != disk.SizeBytes {
		return fmt.Errorf("imported image disk size is %d; expected %d", written, disk.SizeBytes)
	}
	digest, err := hasher.Sum()
	if err != nil {
		return err
	}
	if digest != disk.ContentDigest {
		return fmt.Errorf("imported image disk digest is %s; expected %s", digest, disk.ContentDigest)
	}
	return nil
}

func validateBundleManifest(manifest BundleManifest) error {
	if manifest.Schema != Schema {
		return fmt.Errorf("unsupported image artifact schema %q", manifest.Schema)
	}
	if manifest.Source.Name == "" || manifest.Source.Version < 1 || manifest.Source.CreatedAt.IsZero() {
		return fmt.Errorf("image manifest contains invalid source provenance")
	}
	if manifest.Source.BuildInput != nil {
		if err := buildinput.Validate(*manifest.Source.BuildInput); err != nil {
			return fmt.Errorf("image manifest contains invalid build inputs: %w", err)
		}
	}
	return ValidateLayers(manifest.Layers, manifest.TopHash)
}

func validateLegacyManifest(manifest Manifest) error {
	if manifest.Schema != LegacySchema {
		return fmt.Errorf("unsupported image artifact schema %q", manifest.Schema)
	}
	if manifest.IdentityVersion != LegacyIdentityVersion {
		return fmt.Errorf("unsupported image identity version %d", manifest.IdentityVersion)
	}
	if manifest.Hardware.CPUModel != "" {
		return fmt.Errorf("image identity version %d does not support a CPU model", manifest.IdentityVersion)
	}
	hashValid, hashErr := validDigest(manifest.Hash)
	if hashErr != nil {
		return fmt.Errorf("image manifest contains an invalid SHA-256 digest: %w", hashErr)
	}
	diskDigestValid, diskDigestErr := validDigest(manifest.Disk.ContentDigest)
	if diskDigestErr != nil {
		return fmt.Errorf("image manifest contains an invalid SHA-256 digest: %w", diskDigestErr)
	}
	if !hashValid || !diskDigestValid {
		return fmt.Errorf("image manifest contains an invalid SHA-256 digest")
	}
	if manifest.Source.Name == "" || manifest.Source.Version < 1 || manifest.Source.CreatedAt.IsZero() {
		return fmt.Errorf("image manifest contains invalid source provenance")
	}
	if manifest.Source.BuildInput != nil {
		if err := buildinput.Validate(*manifest.Source.BuildInput); err != nil {
			return fmt.Errorf("image manifest contains invalid build inputs: %w", err)
		}
	}
	if manifest.Disk.Name != "disk."+safeFormat(manifest.Disk.Format) || manifest.Disk.SizeBytes < 0 || manifest.Disk.SizeBytes > maxDiskSize {
		return fmt.Errorf("image manifest contains an invalid disk description")
	}
	if manifest.Hardware.Arch == "" || manifest.Hardware.CPUs < 0 || manifest.Hardware.MemoryMiB < 0 {
		return fmt.Errorf("image manifest contains invalid hardware defaults")
	}
	return nil
}

func strictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return fmt.Errorf("trailing JSON value")
	}
	return nil
}

func imageFromLayer(layer Layer, diskPath string) domain.Image {
	return domain.Image{
		Hash: layer.Hash, ParentHash: layer.ParentHash, DiskPath: diskPath,
		Format: layer.Disk.Format, Arch: layer.Hardware.Arch, CPUModel: layer.Hardware.CPUModel,
		CPUs: layer.Hardware.CPUs, MemoryMiB: layer.Hardware.MemoryMiB,
		BootOnceNetwork: layer.Hardware.BootOnceNetwork, SSHUser: layer.SSHUser,
		Probes: layer.Probes, SizeBytes: layer.Disk.SizeBytes,
		VirtualSizeBytes: layer.VirtualSize, ContentDigest: layer.Disk.ContentDigest,
		Managed: true, IdentityVersion: layer.IdentityVersion,
	}
}

func layerName(image domain.Image) string {
	return layerArchiveName(image.Hash, image.Format)
}

func layerArchiveName(hash, format string) string {
	return "layers/" + strings.TrimPrefix(hash, "sha256:") + "/disk." + safeFormat(format)
}

func layerPartName(hash string, part int) string {
	return fmt.Sprintf("layers/%s/parts/%06d", strings.TrimPrefix(hash, "sha256:"), part)
}

func writeEntry(tw *tar.Writer, name string, size int64, input io.Reader) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: time.Unix(0, 0), Format: tar.FormatPAX}); err != nil {
		return fmt.Errorf("write %s header: %w", name, err)
	}
	if _, err := io.Copy(tw, input); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

func diagnosticClose(primary error, file *os.File) error {
	if err := file.Close(); err != nil {
		return errors.Join(primary, err)
	}
	return primary
}

func safeFormat(format string) string {
	format = strings.TrimPrefix(strings.ToLower(format), ".")
	if format == "" || strings.ContainsAny(format, `/\\`) {
		return "disk"
	}
	return format
}

func validDigest(value string) (bool, error) {
	raw := strings.TrimPrefix(value, "sha256:")
	if len(raw) != sha256.Size*2 || raw == value {
		return false, nil
	}
	_, err := hex.DecodeString(raw)
	return err == nil, err
}
