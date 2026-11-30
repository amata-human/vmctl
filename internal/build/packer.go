// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package build

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	toolpacker "github.com/NVIDIA/vmctl/internal/clients/packer"
	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/probe"
	"github.com/NVIDIA/vmctl/internal/sparsefile"
)

const Entrypoint = toolpacker.Entrypoint

type Packer struct {
	Client toolpacker.Client
	Disks  qemuimg.Client
}

func NewPacker() Packer {
	return Packer{Client: toolpacker.NewLive(nil, nil), Disks: qemuimg.NewLive()}
}

func NewPackerWithClient(client toolpacker.Client) Packer {
	return Packer{Client: client, Disks: qemuimg.NewLive()}
}

func NewPackerWithClients(client toolpacker.Client, disks qemuimg.Client) Packer {
	return Packer{Client: client, Disks: disks}
}

func (p Packer) Inspect(ctx context.Context, directory string, variables map[string]string) (domain.ImageRecipe, error) {
	absDirectory, err := validateDirectory(directory)
	if err != nil {
		return domain.ImageRecipe{}, err
	}
	recipe, err := p.client().Inspect(ctx, toolpacker.InspectRequest{Directory: absDirectory, Variables: variables})
	if err != nil {
		return domain.ImageRecipe{}, packerFailure(absDirectory, err)
	}
	var probes *domain.ProbeRegistration
	if recipe.HasProbes {
		source := filepath.Join(absDirectory, Entrypoint)
		if strings.TrimSpace(recipe.ProbeRegistration) == "" {
			return domain.ImageRecipe{}, invalidProbeMetadata(source, nil, "value must not be empty")
		}
		registration, decodeErr := probe.DecodeRegistration(recipe.ProbeRegistration)
		if decodeErr != nil {
			return domain.ImageRecipe{}, invalidProbeMetadata(source, decodeErr, "probe registration is invalid")
		}
		probes = registration
	}
	return domain.ImageRecipe{
		Parent: recipe.Parent, Format: recipe.Format, Arch: recipe.Architecture,
		CPUModel: recipe.CPUModel, CPUs: recipe.CPUs, MemoryMiB: recipe.MemoryMiB,
		BootOnceNetwork: recipe.BootOnceNetwork, SSHUser: recipe.SSHUser, Probes: probes,
	}, nil
}

func (p Packer) Build(ctx context.Context, directory string, variables map[string]string, parent *domain.Image, recipe domain.ImageRecipe) (_ domain.Image, returnErr error) {
	absDirectory, err := validateDirectory(directory)
	if err != nil {
		return domain.Image{}, err
	}
	buildVariables := cloneVariables(variables)
	parentSource := ""
	parentSize := int64(0)
	cleanupParent := func() error { return nil }
	if parent != nil {
		parentSource, parentSize, cleanupParent, err = p.prepareParent(ctx, *parent)
		if err != nil {
			return domain.Image{}, err
		}
		defer func() { returnErr = diagnostic.WithRelated(returnErr, cleanupParent()) }()
		parentURL := url.URL{Scheme: "file", Path: parentSource}
		buildVariables["vm_parent_url"] = parentURL.String()
		parentDigest, digestErr := fileDigest(parentSource)
		if digestErr != nil {
			return domain.Image{}, diskToolFailure("parent image checksum could not be calculated", parentSource, digestErr)
		}
		buildVariables["vm_parent_checksum"] = parentDigest
		buildVariables["vm_parent_virtual_size_bytes"] = strconv.FormatInt(parentSize, 10)
	}
	artifact, err := p.client().Build(ctx, toolpacker.BuildRequest{Directory: absDirectory, Variables: buildVariables})
	if err != nil {
		return domain.Image{}, packerFailure(absDirectory, err)
	}
	image := imageFromArtifact(artifact, recipe)
	return p.finalizeDisk(ctx, image, parent, parentSource, parentSize)
}

func (p Packer) prepareParent(ctx context.Context, parent domain.Image) (string, int64, func() error, error) {
	if parent.Format != "qcow2" {
		return "", 0, func() error { return nil }, layeredBuildError("parent image format must be qcow2", parent, nil)
	}
	info, err := p.disks().Inspect(ctx, parent.DiskPath)
	if err != nil {
		return "", 0, func() error { return nil }, diskToolFailure("parent image could not be inspected", parent.DiskPath, err)
	}
	if parent.VirtualSizeBytes > 0 && parent.VirtualSizeBytes != info.VirtualSizeBytes {
		return "", 0, func() error { return nil }, layeredBuildError("parent virtual size does not match its disk", parent, nil)
	}
	if parent.ParentHash == "" {
		return parent.DiskPath, info.VirtualSizeBytes, func() error { return nil }, nil
	}
	if info.FullBackingFilename == "" {
		return "", 0, func() error { return nil }, layeredBuildError("parent layer does not resolve its backing image", parent, nil)
	}
	temporary, err := os.MkdirTemp("", "vm-packer-parent-")
	if err != nil {
		return "", 0, func() error { return nil }, fmt.Errorf("create layered Packer parent: %w", err)
	}
	cleanup := func() error { return os.RemoveAll(temporary) }
	prepared := filepath.Join(temporary, "parent.qcow2")
	if err := copyFile(parent.DiskPath, prepared); err != nil {
		return "", 0, func() error { return nil }, diagnostic.WithRelated(fmt.Errorf("prepare layered Packer parent: %w", err), cleanup())
	}
	if err := p.disks().Rebase(ctx, qemuimg.RebaseRequest{
		Path: prepared, Format: "qcow2", BackingPath: info.FullBackingFilename,
		BackingFormat: "qcow2", Unsafe: true,
	}); err != nil {
		return "", 0, func() error { return nil }, diagnostic.WithRelated(diskToolFailure("parent image could not be prepared for Packer", parent.DiskPath, err), cleanup())
	}
	return prepared, info.VirtualSizeBytes, cleanup, nil
}

func (p Packer) finalizeDisk(ctx context.Context, image domain.Image, parent *domain.Image, parentSource string, parentSize int64) (domain.Image, error) {
	info, err := p.disks().Inspect(ctx, image.DiskPath)
	if err != nil {
		return domain.Image{}, diskToolFailure("built image disk could not be inspected", image.DiskPath, err)
	}
	image.VirtualSizeBytes = info.VirtualSizeBytes
	if parent == nil {
		if info.BackingFilename != "" {
			return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "scratch image build unexpectedly produced a dependent disk", Fields: []diagnostic.Field{{Label: "built disk", Value: image.DiskPath}, {Label: "backing file", Value: info.BackingFilename}}, Hint: "remove the backing file from the Packer source or build with '--from <image>'"}
		}
		return image, nil
	}
	if image.Format != "qcow2" || info.Format != "qcow2" {
		return domain.Image{}, layeredBuildError("child image format must be qcow2", *parent, nil)
	}
	if image.Arch != "" && parent.Arch != "" && image.Arch != parent.Arch {
		return domain.Image{}, layeredBuildError("child architecture does not match its parent", *parent, nil)
	}
	if info.FullBackingFilename == "" {
		return domain.Image{}, layeredBuildError("Packer did not build a QCOW child with the selected parent", *parent, nil)
	}
	if err := verifyFile(info.FullBackingFilename, parentSource); err != nil {
		return domain.Image{}, layeredBuildError("Packer used a different backing image than vm selected", *parent, err)
	}
	if info.VirtualSizeBytes < parentSize {
		return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "child image cannot shrink its parent disk", Fields: []diagnostic.Field{{Label: "parent image", Value: parent.Hash}, {Label: "parent virtual size", Value: strconv.FormatInt(parentSize, 10)}, {Label: "child virtual size", Value: strconv.FormatInt(info.VirtualSizeBytes, 10)}}, Hint: "increase disk_size in Image.pkr.hcl to at least the parent virtual size"}
	}
	canonicalBacking := filepath.Join("..", strings.TrimPrefix(parent.Hash, "sha256:"), filepath.Base(parent.DiskPath))
	if err := p.disks().Rebase(ctx, qemuimg.RebaseRequest{
		Path: image.DiskPath, Format: "qcow2", BackingPath: canonicalBacking,
		BackingFormat: "qcow2", Unsafe: true,
	}); err != nil {
		return domain.Image{}, diskToolFailure("child image backing reference could not be canonicalized", image.DiskPath, err)
	}
	image.ParentHash = parent.Hash
	return image, nil
}

func (p Packer) disks() qemuimg.Client {
	if p.Disks == nil {
		return qemuimg.NewLive()
	}
	return p.Disks
}

func cloneVariables(variables map[string]string) map[string]string {
	result := make(map[string]string, len(variables)+3)
	for key, value := range variables {
		result[key] = value
	}
	return result
}

func copyFile(sourcePath, destinationPath string) (returnErr error) {
	source, err := os.Open(sourcePath) // #nosec G304 -- sourcePath is the resolved image artifact selected for the build
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, source.Close()) }()
	destination, err := os.OpenFile(destinationPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- destinationPath is fixed beneath the private build staging directory
	if err != nil {
		return err
	}
	sparseDestination := sparsefile.NewWriter(destination)
	_, copyErr := io.Copy(sparseDestination, source)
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
	return copyErr
}

func fileDigest(path string) (_ string, returnErr error) {
	file, err := os.Open(path) // #nosec G304 -- path is the resolved image artifact whose digest is being calculated
	if err != nil {
		return "", err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(hasher.Sum(nil)), nil
}

func verifyFile(observedPath, expectedPath string) error {
	observed, err := fileDigest(observedPath)
	if err != nil {
		return fmt.Errorf("calculate observed backing disk digest: %w", err)
	}
	expected, err := fileDigest(expectedPath)
	if err != nil {
		return fmt.Errorf("calculate expected backing disk digest: %w", err)
	}
	if observed != expected {
		return fmt.Errorf("backing disk digest is %s; expected %s", observed, expected)
	}
	return nil
}

func layeredBuildError(problem string, parent domain.Image, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "layered image build is invalid", Fields: []diagnostic.Field{{Label: "parent image", Value: parent.Hash}, {Label: "problem", Value: problem}}, Hint: "configure the Packer QEMU source with disk_image=true, format=\"qcow2\", use_backing_file=true, and the vm_parent_url and vm_parent_checksum variables", Cause: cause}
}

func diskToolFailure(summary, path string, cause error) error {
	hint := "inspect the QCOW image and retry"
	if errors.Is(cause, qemuimg.ErrNotInstalled) {
		hint = "install qemu-utils and retry"
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{{Label: "disk", Value: path}}, Hint: hint, Cause: cause}
}

func (p Packer) client() toolpacker.Client {
	if p.Client == nil {
		return toolpacker.NewLive(nil, nil)
	}
	return p.Client
}

func validateDirectory(directory string) (string, error) {
	absDirectory, err := filepath.Abs(directory)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image build directory is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: directory}}, Cause: err}
	}
	info, err := os.Stat(absDirectory)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "image build directory was not found", Fields: []diagnostic.Field{{Label: "expected path", Value: absDirectory}}, Hint: "correct the image build path or create the directory", Cause: err}
	}
	if !info.IsDir() {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "expected an image build directory", Fields: []diagnostic.Field{{Label: "expected path", Value: absDirectory}, {Label: "found", Value: "regular file"}}}
	}
	entrypoint := filepath.Join(absDirectory, Entrypoint)
	info, err = os.Stat(entrypoint)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "image build entrypoint was not found", Fields: []diagnostic.Field{{Label: "expected path", Value: entrypoint}}, Hint: "add 'Image.pkr.hcl' or correct the build directory", Cause: err}
	}
	if info.IsDir() {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "expected an image build entrypoint file", Fields: []diagnostic.Field{{Label: "expected path", Value: entrypoint}, {Label: "found", Value: "directory"}}}
	}
	return absDirectory, nil
}

func packerFailure(directory string, cause error) error {
	if errors.Is(cause, toolpacker.ErrNotInstalled) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image builder is not installed", Fields: []diagnostic.Field{{Label: "required executable", Value: "packer"}}, Hint: "install Packer and retry", Cause: cause}
	}
	var command *toolpacker.CommandError
	if errors.As(cause, &command) {
		summary := "image build failed"
		if command.Stage == toolpacker.StageInspect {
			summary = "image recipe inspection failed"
		} else if command.Stage == toolpacker.StageInitialize {
			summary = "image builder initialization failed"
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{
			{Label: "build directory", Value: directory}, {Label: "builder", Value: "packer"},
			{Label: "phase", Value: string(command.Stage)},
			{Label: "failing command", Value: strings.Join(append([]string{command.Executable}, command.Arguments...), " ")},
		}, Cause: cause}
	}
	var recipe *toolpacker.RecipeError
	if errors.As(cause, &recipe) {
		fields := []diagnostic.Field{{Label: "build directory", Value: directory}, {Label: "problem", Value: string(recipe.Problem)}}
		hint := "use a supported Packer release and inspect the machine-readable recipe output"
		if recipe.Field != "" {
			fields = append(fields, diagnostic.Field{Label: "field", Value: recipe.Field})
			if recipe.Problem == toolpacker.RecipeInvalidParent {
				hint = "declare local.vm_from as one non-empty quoted image name, or omit it for a scratch build"
			} else {
				hint = "correct the reserved local.vm_* runtime metadata in Image.pkr.hcl"
			}
		}
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image recipe metadata is invalid", Fields: fields, Hint: hint, Cause: cause}
	}
	var artifact *toolpacker.ArtifactError
	if errors.As(cause, &artifact) {
		return &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "image builder output is invalid",
			Fields: []diagnostic.Field{{Label: "build directory", Value: directory}, {Label: "problem", Value: string(artifact.Problem)}},
			Hint:   "inspect the Packer machine-readable artifact output", Cause: cause,
		}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image build failed", Fields: []diagnostic.Field{{Label: "build directory", Value: directory}, {Label: "builder", Value: "packer"}}, Cause: cause}
}

func imageFromArtifact(artifact toolpacker.Artifact, recipe domain.ImageRecipe) domain.Image {
	return domain.Image{
		DiskPath: artifact.DiskPath, Format: recipe.Format, Arch: recipe.Arch,
		CPUModel: recipe.CPUModel, CPUs: recipe.CPUs, MemoryMiB: recipe.MemoryMiB,
		BootOnceNetwork: recipe.BootOnceNetwork, SSHUser: recipe.SSHUser, Probes: recipe.Probes,
	}
}

func invalidProbeMetadata(source string, cause error, problem string) error {
	return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "image build metadata is invalid", Fields: []diagnostic.Field{{Label: "source", Value: source}, {Label: "field", Value: "local.vm_probes"}, {Label: "problem", Value: problem}}, Cause: cause}
}
