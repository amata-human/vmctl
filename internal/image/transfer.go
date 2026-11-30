// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
)

type ExportRequest struct {
	Target      string
	Destination string
	Output      io.Writer
	Flatten     bool
}

type ExportResult struct {
	Image    domain.Image
	Streamed bool
}

type ImportRequest struct {
	SourcePath string
	Input      io.Reader
	Tag        string
	Replace    bool
}

type ArtifactImportRequest struct {
	Source       io.Reader
	SourceLabel  string
	Tag          string
	Replace      bool
	ExpectedHash string
	ExpectedArch string
}

// BundleImportRequest publishes an already decoded chain. The caller owns its
// temporary files until ImportBundle returns.
type BundleImportRequest struct {
	Bundle       imageartifact.Bundle
	SourceLabel  string
	Tag          string
	Replace      bool
	ExpectedHash string
	ExpectedArch string
}

func (s ImageService) Export(ctx context.Context, request ExportRequest) (result ExportResult, returnErr error) {
	if s.Store == nil {
		return ExportResult{}, invalidOperation("image store is unavailable")
	}
	if request.Target == "" {
		return ExportResult{}, invalidOperation("image export target is empty")
	}
	if request.Destination == "" {
		return ExportResult{}, invalidOperation("image export destination is empty")
	}
	if err := ctx.Err(); err != nil {
		return ExportResult{}, err
	}
	image, chain, err := s.resolveExportChain(ctx, request.Target)
	if err != nil {
		return ExportResult{}, err
	}
	var cleanup func() error
	if request.Flatten {
		image, cleanup, err = s.prepareFlattenedExport(ctx, request.Target, image, chain)
		if err != nil {
			return ExportResult{}, err
		}
		chain = []domain.Image{image}
	}
	defer func() {
		if cleanup != nil {
			if cleanupErr := cleanup(); cleanupErr != nil {
				if returnErr == nil {
					returnErr = cleanupErr
				} else {
					returnErr = diagnostic.WithRelated(returnErr, cleanupErr)
				}
			}
		}
	}()
	if request.Destination == "-" {
		if request.Output == nil {
			return ExportResult{}, invalidOperation("image export stream is unavailable")
		}
		if err := writeResolvedArtifact(ctx, image, chain, request.Output, s.Compression); err != nil {
			return ExportResult{}, exportError(request.Target, "standard output", err)
		}
		return ExportResult{Image: image, Streamed: true}, nil
	}
	if err := writeArtifactFile(ctx, request.Destination, func(writer io.Writer) error {
		if err := writeResolvedArtifact(ctx, image, chain, writer, s.Compression); err != nil {
			return err
		}
		if cleanup == nil {
			return nil
		}
		cleanupErr := cleanup()
		if cleanupErr == nil {
			cleanup = nil
		}
		return cleanupErr
	}); err != nil {
		if diagnostic.Primary(err) != nil {
			return ExportResult{}, err
		}
		return ExportResult{}, exportError(request.Target, request.Destination, err)
	}
	return ExportResult{Image: image}, nil
}

// ExportArtifact writes one verified image envelope to output. Registry
// transport composes this capability without resolving or validating images in
// a command adapter.
func (s ImageService) ExportArtifact(ctx context.Context, target string, output io.Writer) (domain.Image, error) {
	image, err := s.ResolveExport(ctx, target)
	if err != nil {
		return domain.Image{}, err
	}
	if err := s.WriteArtifact(ctx, image, output); err != nil {
		return domain.Image{}, err
	}
	return image, nil
}

func (s ImageService) ResolveExport(ctx context.Context, target string) (domain.Image, error) {
	image, _, err := s.resolveExportChain(ctx, target)
	return image, err
}

// ResolveExportBundle resolves and verifies immutable artifacts once, allowing
// registry transport to encode OCI blobs directly from the managed disks.
func (s ImageService) ResolveExportBundle(ctx context.Context, target string) (imageartifact.Bundle, error) {
	image, chain, err := s.resolveExportChain(ctx, target)
	if err != nil {
		return imageartifact.Bundle{}, err
	}
	return imageartifact.Bundle{
		Image: image, Layers: chain,
		Source: imageartifact.Source{Name: image.Tag, Version: image.Version, CreatedAt: image.CreatedAt.UTC(), BuildInput: image.BuildInput},
	}, nil
}

func (s ImageService) resolveExportChain(ctx context.Context, target string) (domain.Image, []domain.Image, error) {
	if s.Store == nil {
		return domain.Image{}, nil, invalidOperation("image store is unavailable")
	}
	if target == "" {
		return domain.Image{}, nil, invalidOperation("image export target is empty")
	}
	if err := ctx.Err(); err != nil {
		return domain.Image{}, nil, err
	}
	image, err := s.Store.ResolveImage(ctx, target)
	if err != nil {
		return domain.Image{}, nil, err
	}
	chain, err := s.Store.ResolveImageChain(ctx, image)
	if err != nil {
		return domain.Image{}, nil, err
	}
	if err := verifyImageChain(ctx, s.Store, chain); err != nil {
		return domain.Image{}, nil, err
	}
	return image, chain, nil
}

func (s ImageService) WriteArtifact(ctx context.Context, image domain.Image, output io.Writer) error {
	if s.Store == nil {
		return invalidOperation("image store is unavailable")
	}
	if output == nil {
		return invalidOperation("image export stream is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	chain, err := s.Store.ResolveImageChain(ctx, image)
	if err != nil {
		return err
	}
	return writeResolvedArtifact(ctx, image, chain, output, s.Compression)
}

func writeResolvedArtifact(ctx context.Context, image domain.Image, chain []domain.Image, output io.Writer, settings compress.Settings) error {
	if output == nil {
		return invalidOperation("image export stream is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return imageartifact.WriteWithSettings(output, image, settings, chain)
}

func (s ImageService) prepareFlattenedExport(ctx context.Context, target string, source domain.Image, chain []domain.Image) (_ domain.Image, _ func() error, returnErr error) {
	if s.Disks == nil {
		return domain.Image{}, nil, invalidOperation("image layer transformation is unavailable")
	}
	if s.removeAll == nil {
		return domain.Image{}, nil, invalidOperation("image export cleanup is unavailable")
	}
	topInfo, err := s.inspectLocalExportChain(ctx, chain)
	if err != nil {
		return domain.Image{}, nil, flattenSourceError(target, err)
	}
	temporary, err := action.DoValue(ctx, "create temporary flattened image storage", func() (string, error) {
		return os.MkdirTemp(s.Store.Dir(), ".export-flatten-")
	})
	if err != nil {
		primary := &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "temporary flattened image storage could not be created",
			Fields: []diagnostic.Field{{Label: "expected path", Value: s.Store.Dir()}}, Cause: err,
		}
		if temporary != "" {
			return domain.Image{}, nil, diagnostic.WithRelated(primary, s.cleanupFlattenedExport(ctx, temporary))
		}
		return domain.Image{}, nil, primary
	}
	cleanup := func() error { return s.cleanupFlattenedExport(ctx, temporary) }
	cleanupOwnedByCaller := false
	defer func() {
		if !cleanupOwnedByCaller {
			if cleanupErr := cleanup(); cleanupErr != nil {
				if returnErr == nil {
					returnErr = cleanupErr
				} else {
					returnErr = diagnostic.WithRelated(returnErr, cleanupErr)
				}
			}
		}
	}()

	diskPath := filepath.Join(temporary, "disk.qcow2")
	if err := s.Disks.Convert(ctx, qemuimg.ConvertRequest{Source: source.DiskPath, Destination: diskPath, Format: "qcow2", Sparse: true}); err != nil {
		return domain.Image{}, nil, flattenTransformError(target, "convert image chain", err)
	}
	info, err := s.Disks.Inspect(ctx, diskPath)
	if err != nil {
		return domain.Image{}, nil, flattenTransformError(target, "inspect flattened disk", err)
	}
	if info.Format != "qcow2" {
		return domain.Image{}, nil, invalidFlattenedDisk(target, fmt.Sprintf("disk format is %q; expected %q", info.Format, "qcow2"))
	}
	if info.BackingFilename != "" || info.FullBackingFilename != "" {
		return domain.Image{}, nil, invalidFlattenedDisk(target, "disk still references a backing file")
	}
	if info.VirtualSizeBytes != topInfo.VirtualSizeBytes {
		return domain.Image{}, nil, invalidFlattenedDisk(target, fmt.Sprintf("virtual size is %d; expected %d", info.VirtualSizeBytes, topInfo.VirtualSizeBytes))
	}
	size, contentDigest, err := digestExportDisk(ctx, diskPath)
	if err != nil {
		return domain.Image{}, nil, flattenTransformError(target, "verify flattened disk content", err)
	}
	flattened := source
	flattened.ID = ""
	flattened.Hash = ""
	flattened.Current = false
	flattened.DiskPath = diskPath
	flattened.Format = "qcow2"
	flattened.SizeBytes = size
	flattened.ContentDigest = contentDigest
	flattened.ParentHash = ""
	flattened.BuildInput = nil
	flattened.VirtualSizeBytes = info.VirtualSizeBytes
	flattened.Managed = true
	flattened.IdentityVersion = imageartifact.IdentityVersion
	flattened.Hash, err = imageartifact.Hash(flattened)
	if err != nil {
		return domain.Image{}, nil, flattenTransformError(target, "calculate flattened image identity", err)
	}
	cleanupOwnedByCaller = true
	return flattened, cleanup, nil
}

func (s ImageService) inspectLocalExportChain(ctx context.Context, chain []domain.Image) (qemuimg.Info, error) {
	if len(chain) == 0 {
		return qemuimg.Info{}, errors.New("resolved image chain is empty")
	}
	var top qemuimg.Info
	for index, layer := range chain {
		info, err := s.Disks.Inspect(ctx, layer.DiskPath)
		if err != nil {
			return qemuimg.Info{}, fmt.Errorf("inspect image layer %q: %w", layer.Hash, err)
		}
		if info.Format != layer.Format {
			return qemuimg.Info{}, fmt.Errorf("image layer %q disk format is %q; expected %q", layer.Hash, info.Format, layer.Format)
		}
		if layer.VirtualSizeBytes > 0 && info.VirtualSizeBytes != layer.VirtualSizeBytes {
			return qemuimg.Info{}, fmt.Errorf("image layer %q virtual size is %d; expected %d", layer.Hash, info.VirtualSizeBytes, layer.VirtualSizeBytes)
		}
		if index == 0 {
			if info.BackingFilename != "" || info.FullBackingFilename != "" {
				return qemuimg.Info{}, fmt.Errorf("image root layer %q unexpectedly has a backing file", layer.Hash)
			}
		} else {
			parent := chain[index-1]
			canonical := filepath.Join("..", strings.TrimPrefix(parent.Hash, "sha256:"), filepath.Base(parent.DiskPath))
			if filepath.Clean(info.BackingFilename) != filepath.Clean(canonical) {
				return qemuimg.Info{}, fmt.Errorf("image layer %q backing reference is %q; expected %q", layer.Hash, info.BackingFilename, canonical)
			}
			if filepath.Clean(info.FullBackingFilename) != filepath.Clean(parent.DiskPath) {
				return qemuimg.Info{}, fmt.Errorf("image layer %q resolves backing file %q; expected %q", layer.Hash, info.FullBackingFilename, parent.DiskPath)
			}
		}
		top = info
	}
	return top, nil
}

func digestExportDisk(ctx context.Context, path string) (int64, string, error) {
	return contentdigest.File(ctx, path, contentdigest.Nonzero)
}

func (s ImageService) cleanupFlattenedExport(ctx context.Context, path string) error {
	cleanupContext := context.WithoutCancel(ctx)
	removeErr := action.Do(cleanupContext, "remove temporary flattened image storage", func() error {
		return s.removeAll(path)
	})
	syncErr := action.Do(cleanupContext, "sync temporary flattened image cleanup", func() error {
		return syncExportDirectory(filepath.Dir(path))
	})
	if cause := errors.Join(removeErr, syncErr); cause != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "temporary flattened image storage could not be durably removed",
			Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: cause,
		}
	}
	return nil
}

func syncExportDirectory(path string) error {
	directory, err := os.Open(path) // #nosec G304 -- path is the managed state directory containing temporary export storage
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	if errors.Is(syncErr, os.ErrInvalid) {
		syncErr = nil
	}
	return errors.Join(syncErr, directory.Close())
}

func flattenSourceError(target string, cause error) error {
	code := diagnostic.CodeCorrupt
	summary := "image layer chain is invalid"
	hint := "rebuild or re-import the image before retrying with '--flatten'"
	if errors.Is(cause, qemuimg.ErrNotInstalled) {
		code = diagnostic.CodeUnavailable
		summary = "image layer chain could not be inspected"
		hint = "install qemu-utils and retry"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{{Label: "image", Value: target}}, Hint: hint, Cause: cause,
	}
}

func flattenTransformError(target, stage string, cause error) error {
	hint := "verify the source image chain and available temporary storage, then retry"
	if errors.Is(cause, qemuimg.ErrNotInstalled) {
		hint = "install qemu-utils and retry"
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "image could not be flattened",
		Fields: []diagnostic.Field{{Label: "image", Value: target}, {Label: "stage", Value: stage}}, Hint: hint, Cause: cause,
	}
}

func invalidFlattenedDisk(target, problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeCorrupt, Summary: "flattened image disk is invalid",
		Fields: []diagnostic.Field{{Label: "image", Value: target}, {Label: "problem", Value: problem}},
		Hint:   "inspect the source image chain and retry",
	}
}

func (s ImageService) Import(ctx context.Context, request ImportRequest) (domain.Image, error) {
	if s.Store == nil {
		return domain.Image{}, invalidOperation("image store is unavailable")
	}
	if request.SourcePath == "" {
		return domain.Image{}, invalidOperation("image import source is empty")
	}
	if request.SourcePath == "-" {
		return s.ImportArtifact(ctx, ArtifactImportRequest{
			Source: request.Input, SourceLabel: request.SourcePath,
			Tag: request.Tag, Replace: request.Replace,
		})
	}
	source, err := os.Open(request.SourcePath)
	if err != nil {
		return domain.Image{}, importOpenError(request.SourcePath, err)
	}
	info, statErr := source.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		primary := &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "image artifact must be a regular file",
			Fields: []diagnostic.Field{{Label: "expected path", Value: request.SourcePath}}, Cause: statErr,
		}
		return domain.Image{}, diagnostic.WithRelated(primary, source.Close())
	}
	published, importErr := s.ImportArtifact(ctx, ArtifactImportRequest{
		Source: source, SourceLabel: request.SourcePath, Tag: request.Tag, Replace: request.Replace,
	})
	closeErr := source.Close()
	if importErr != nil {
		return domain.Image{}, diagnostic.WithRelated(importErr, closeErr)
	}
	if closeErr != nil {
		return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image artifact could not be closed", Fields: []diagnostic.Field{{Label: "source", Value: request.SourcePath}}, Cause: closeErr}
	}
	return published, nil
}

// ImportArtifact decodes a local image envelope and publishes it through the
// same validation and publication path as an unpacked registry transfer.
func (s ImageService) ImportArtifact(ctx context.Context, request ArtifactImportRequest) (_ domain.Image, returnErr error) {
	if s.Store == nil {
		return domain.Image{}, invalidOperation("image store is unavailable")
	}
	if request.Source == nil {
		return domain.Image{}, invalidOperation("image import stream is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return domain.Image{}, err
	}
	if _, err := s.Store.ListImages(ctx); err != nil {
		return domain.Image{}, err
	}
	imageDirectory := filepath.Join(s.Store.Dir(), "images")
	if err := os.MkdirAll(imageDirectory, 0o700); err != nil {
		return domain.Image{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "image import storage cannot be created",
			Fields: []diagnostic.Field{{Label: "expected path", Value: imageDirectory}}, Cause: err,
		}
	}
	temporary, err := os.MkdirTemp(imageDirectory, ".import-")
	if err != nil {
		return domain.Image{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "temporary image import storage cannot be created",
			Fields: []diagnostic.Field{{Label: "expected path", Value: imageDirectory}}, Cause: err,
		}
	}
	defer func() {
		if cleanupErr := os.RemoveAll(temporary); cleanupErr != nil {
			cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "temporary image import storage could not be removed", Fields: []diagnostic.Field{{Label: "expected path", Value: temporary}}, Cause: cleanupErr}
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()
	bundle, err := imageartifact.ReadBundle(request.Source, temporary)
	if err != nil {
		return domain.Image{}, &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "image artifact is invalid",
			Fields: []diagnostic.Field{{Label: "source", Value: request.SourceLabel}, {Label: "problem", Value: "artifact content could not be decoded"}},
			Hint:   "obtain a complete artifact exported by a compatible vm version", Cause: err,
		}
	}
	return s.ImportBundle(ctx, BundleImportRequest{
		Bundle: bundle, SourceLabel: request.SourceLabel, Tag: request.Tag,
		Replace: request.Replace, ExpectedHash: request.ExpectedHash, ExpectedArch: request.ExpectedArch,
	})
}

// ImportBundle validates and publishes a decoded chain. Publication verifies
// disk content again while copying into the immutable store; callers cannot
// bypass content verification by supplying a predecoded bundle.
func (s ImageService) ImportBundle(ctx context.Context, request BundleImportRequest) (domain.Image, error) {
	if s.Store == nil {
		return domain.Image{}, invalidOperation("image store is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return domain.Image{}, err
	}
	if _, err := s.Store.ListImages(ctx); err != nil {
		return domain.Image{}, err
	}
	bundle := request.Bundle
	if err := imageartifact.ValidateBundle(bundle); err != nil {
		return domain.Image{}, importedLayerError(request.SourceLabel, err)
	}
	if err := s.validateImportedLayers(ctx, bundle.Layers); err != nil {
		return domain.Image{}, importedLayerError(request.SourceLabel, err)
	}
	image, provenance := bundle.Image, bundle.Source
	if request.ExpectedHash != "" && image.Hash != request.ExpectedHash {
		return domain.Image{}, &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "remote image metadata does not match its artifact",
			Fields: []diagnostic.Field{{Label: "source", Value: request.SourceLabel}, {Label: "config hash", Value: request.ExpectedHash}, {Label: "artifact hash", Value: image.Hash}},
		}
	}
	if request.ExpectedArch != "" && image.Arch != request.ExpectedArch {
		return domain.Image{}, &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "remote image architecture does not match its artifact",
			Fields: []diagnostic.Field{{Label: "source", Value: request.SourceLabel}, {Label: "config architecture", Value: request.ExpectedArch}, {Label: "artifact architecture", Value: image.Arch}},
		}
	}
	tag := request.Tag
	if tag == "" {
		tag = provenance.Name
	}
	if s.newIdentifier == nil || s.now == nil {
		return domain.Image{}, invalidOperation("image import identity allocation is unavailable")
	}
	id, err := s.newIdentifier()
	if err != nil {
		return domain.Image{}, err
	}
	image.ID, image.Tag, image.CreatedAt = id, tag, s.now().UTC()
	if err := ctx.Err(); err != nil {
		return domain.Image{}, err
	}
	for _, layer := range bundle.Layers[:len(bundle.Layers)-1] {
		if _, err := s.Store.PublishImageArtifact(ctx, layer); err != nil {
			if diagnostic.Primary(err) != nil {
				return domain.Image{}, err
			}
			return domain.Image{}, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "image parent layer could not be published",
				Fields: []diagnostic.Field{{Label: "source", Value: request.SourceLabel}, {Label: "layer hash", Value: layer.Hash}}, Cause: err,
			}
		}
	}
	published, err := s.Store.PublishImportedImage(ctx, image, request.Replace)
	if err != nil {
		if diagnostic.Primary(err) != nil {
			return domain.Image{}, err
		}
		return domain.Image{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "image artifact could not be published",
			Fields: []diagnostic.Field{{Label: "source", Value: request.SourceLabel}, {Label: "image", Value: tag}}, Cause: err,
		}
	}
	return published, nil
}

func (s ImageService) validateImportedLayers(ctx context.Context, layers []domain.Image) error {
	if s.Disks == nil {
		return invalidOperation("image layer inspection is unavailable")
	}
	for index, layer := range layers {
		info, err := s.Disks.Inspect(ctx, layer.DiskPath)
		if err != nil {
			return fmt.Errorf("inspect image layer %q: %w", layer.Hash, err)
		}
		if info.Format != layer.Format {
			return fmt.Errorf("image layer %q disk format is %q; expected %q", layer.Hash, info.Format, layer.Format)
		}
		if layer.VirtualSizeBytes > 0 && info.VirtualSizeBytes != layer.VirtualSizeBytes {
			return fmt.Errorf("image layer %q virtual size is %d; expected %d", layer.Hash, info.VirtualSizeBytes, layer.VirtualSizeBytes)
		}
		if index == 0 {
			if info.BackingFilename != "" || info.FullBackingFilename != "" {
				backing := info.BackingFilename
				if backing == "" {
					backing = info.FullBackingFilename
				}
				return fmt.Errorf("image root layer %q unexpectedly has backing file %q", layer.Hash, backing)
			}
			continue
		}
		parent := layers[index-1]
		canonical := filepath.Join("..", strings.TrimPrefix(parent.Hash, "sha256:"), filepath.Base(parent.DiskPath))
		if filepath.Clean(info.BackingFilename) != filepath.Clean(canonical) {
			return fmt.Errorf("image layer %q backing reference is %q; expected %q", layer.Hash, info.BackingFilename, canonical)
		}
		if filepath.Clean(info.FullBackingFilename) != filepath.Clean(parent.DiskPath) {
			return fmt.Errorf("image layer %q resolves backing file %q; expected %q", layer.Hash, info.FullBackingFilename, parent.DiskPath)
		}
	}
	return nil
}

func importedLayerError(source string, cause error) error {
	code := diagnostic.CodeCorrupt
	summary := "image artifact layer chain is invalid"
	hint := "obtain a complete artifact exported by a compatible vm version"
	if errors.Is(cause, qemuimg.ErrNotInstalled) {
		code = diagnostic.CodeUnavailable
		summary = "image artifact layer chain could not be inspected"
		hint = "install qemu-utils and retry"
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "source", Value: source}}, Hint: hint, Cause: cause}
}

func writeArtifactFile(ctx context.Context, path string, write func(io.Writer) error) (returnErr error) {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".vm-image-export-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() {
		if cleanupErr := os.Remove(temporaryPath); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = diagnostic.WithRelated(returnErr, cleanupErr)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return diagnostic.WithRelated(err, temporary.Close())
	}
	writeErr := write(temporary)
	if writeErr == nil {
		writeErr = temporary.Sync()
	}
	if closeErr := temporary.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return writeErr
	}
	if err := action.Do(ctx, "publish exported image artifact", func() error {
		return os.Link(temporaryPath, path)
	}); err != nil {
		return err
	}
	if err := action.Do(ctx, "remove temporary exported image artifact", func() error {
		return os.Remove(temporaryPath)
	}); err != nil {
		rollbackErr := action.Do(context.WithoutCancel(ctx), "roll back exported image artifact", func() error {
			return os.Remove(path)
		})
		if errors.Is(rollbackErr, os.ErrNotExist) {
			rollbackErr = nil
		}
		return diagnostic.WithRelated(err, rollbackErr)
	}
	directoryFile, err := os.Open(directory) // #nosec G304 -- directory is the managed export destination being durably synchronized
	if err != nil {
		return err
	}
	syncErr := directoryFile.Sync()
	closeErr := directoryFile.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func importOpenError(path string, cause error) error {
	code := diagnostic.CodeUnavailable
	summary := "image artifact cannot be opened"
	hint := "verify the artifact path and its permissions"
	if errors.Is(cause, os.ErrNotExist) {
		code, summary = diagnostic.CodeNotFound, "image artifact was not found"
		hint = "correct the artifact path or use '-' to read from standard input"
	} else if errors.Is(cause, os.ErrPermission) {
		code, summary = diagnostic.CodePermission, "image artifact cannot be read"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: hint, Cause: cause,
	}
}

func exportError(target, destination string, cause error) error {
	code := diagnostic.CodeUnavailable
	summary := "image artifact could not be exported"
	hint := "verify the destination directory and available space"
	if errors.Is(cause, os.ErrExist) {
		code, summary = diagnostic.CodeConflict, "image artifact destination already exists"
		hint = "choose a different destination or remove the existing file"
	} else if errors.Is(cause, os.ErrPermission) {
		code, summary = diagnostic.CodePermission, "image artifact destination is not writable"
		hint = "choose a writable destination or correct its permissions"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{{Label: "image", Value: target}, {Label: "destination", Value: destination}},
		Hint:   hint, Cause: cause,
	}
}
