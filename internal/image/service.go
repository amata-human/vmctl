// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"golang.org/x/sync/errgroup"
)

var (
	ErrImageInUse   = errors.New("image is in use")
	ErrImageChanged = errors.New("image catalog changed during operation")
)

const parallelImageValidationJobs = 4

type Store interface {
	Dir() string
	DefaultKey(context.Context) (identity.Key, error)
	CheckImageBuild(context.Context, string) error
	TagImage(context.Context, string, string, string, time.Time) (domain.Image, error)
	PublishImage(context.Context, domain.Image) (domain.Image, error)
	PublishImageArtifact(context.Context, domain.Image) (domain.Image, error)
	PublishImportedImage(context.Context, domain.Image, bool) (domain.Image, error)
	ListImages(context.Context) ([]domain.Image, error)
	ListImageArtifacts(context.Context) ([]domain.Image, error)
	ResolveImage(context.Context, string) (domain.Image, error)
	ResolveImageChain(context.Context, domain.Image) ([]domain.Image, error)
	VerifyImageContext(context.Context, domain.Image) error
	PruneImageArtifacts(context.Context) ([]domain.Image, error)
	InspectImageRemoval(context.Context, string) ([]domain.Image, []identifier.Candidate, error)
	RemoveImageIf(context.Context, string, func([]domain.Image, []identifier.Candidate) error) ([]domain.Image, error)
	InspectUnusedImagePrune(context.Context, bool) ([]domain.Image, error)
	PruneUnusedImagesIf(context.Context, bool, func([]domain.Image) error) ([]domain.Image, error)
}

type Builder interface {
	Build(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error)
}

// RecipeInspector is optional so alternate builders can remain recipe-agnostic.
// The Packer builder implements it to expose metadata owned by Image.pkr.hcl.
type RecipeInspector interface {
	Inspect(context.Context, string, map[string]string) (domain.ImageRecipe, error)
}

type MachineDestroyer interface {
	Destroy(context.Context, lifecycle.DestructionRequest) (domain.Machine, error)
}

type ImageService struct {
	Compression compress.Settings
	Store       Store
	Machines    MachineDestroyer
	Builder     Builder
	Disks       qemuimg.Client
	Capturer    DiskCapturer

	MachineTimeout time.Duration
	ensureIdentity func(context.Context, string) (identity.Identity, error)
	newIdentifier  func() (string, error)
	now            func() time.Time
	remove         func(string) error
	removeAll      func(string) error
}

func verifyImageChain(ctx context.Context, store Store, chain []domain.Image) error {
	return verifyImageChainWithJobs(ctx, store, chain, parallelImageValidationJobs)
}

func verifyImageChainWithJobs(ctx context.Context, store Store, chain []domain.Image, jobs int) error {
	if jobs < 1 {
		return invalidOperation("image validation concurrency must be positive")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	group, groupContext := errgroup.WithContext(ctx)
	group.SetLimit(jobs)
	for index := range chain {
		layer := chain[index]
		group.Go(func() error {
			if err := groupContext.Err(); err != nil {
				return nil
			}
			return store.VerifyImageContext(groupContext, layer)
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}

func NewImageService(store Store, machines MachineDestroyer, builder Builder, configs ...vmdconfig.VMDConfig) ImageService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return ImageService{
		Compression: config.Compression, Store: store, Machines: machines, Builder: builder, Disks: qemuimg.NewLive(), MachineTimeout: config.CleanupTimeout,
		ensureIdentity: func(ctx context.Context, _ string) (identity.Identity, error) {
			key, err := store.DefaultKey(ctx)
			if err != nil {
				return identity.Identity{}, err
			}
			return key.Materialize(ctx, store.Dir(), false)
		}, newIdentifier: identifier.New,
		now: time.Now, remove: os.Remove, removeAll: os.RemoveAll,
	}
}

type DeletionRequest struct {
	Target string
	Force  bool
}

type TagRequest struct {
	Source string
	Target string
}

func (s ImageService) Tag(ctx context.Context, request TagRequest) (domain.Image, error) {
	if s.Store == nil {
		return domain.Image{}, invalidOperation("image store is unavailable")
	}
	if request.Source == "" {
		return domain.Image{}, invalidOperation("image tag source is empty")
	}
	if request.Target == "" {
		return domain.Image{}, invalidOperation("image tag target is empty")
	}
	if s.newIdentifier == nil || s.now == nil {
		return domain.Image{}, invalidOperation("image tag dependencies are unavailable")
	}
	id, err := s.newIdentifier()
	if err != nil {
		return domain.Image{}, err
	}
	return s.Store.TagImage(ctx, request.Source, request.Target, id, s.now().UTC())
}

type imageSnapshot struct {
	ID       string
	Tag      string
	Hash     string
	Version  int64
	Current  bool
	DiskPath string
	Managed  bool
}

func (s ImageService) Delete(ctx context.Context, request DeletionRequest) ([]domain.Image, error) {
	if s.Store == nil {
		return nil, invalidOperation("image store is unavailable")
	}
	if request.Target == "" {
		return nil, invalidOperation("image deletion target is empty")
	}
	if s.remove == nil || s.removeAll == nil {
		return nil, invalidOperation("image artifact cleanup is unavailable")
	}
	images, dependents, err := s.Store.InspectImageRemoval(ctx, request.Target)
	if err != nil {
		return nil, err
	}
	if len(dependents) != 0 && !request.Force {
		return nil, imageInUseError(request.Target, dependents)
	}
	if len(dependents) != 0 && s.Machines == nil {
		return nil, invalidOperation("dependent machine destruction is unavailable")
	}
	snapshot := snapshotImages(images)
	for _, dependent := range dependents {
		operationContext := ctx
		cancel := func() {}
		if s.MachineTimeout > 0 {
			operationContext, cancel = context.WithTimeout(ctx, s.MachineTimeout)
		}
		_, destroyErr := s.Machines.Destroy(operationContext, lifecycle.DestructionRequest{
			Target: dependent.ID, Force: true, RemovePublications: true, AllowStackManaged: true,
		})
		cancel()
		if destroyErr != nil {
			return nil, destroyErr
		}
	}
	removed, err := s.Store.RemoveImageIf(ctx, request.Target, func(current []domain.Image, blockers []identifier.Candidate) error {
		if !reflect.DeepEqual(snapshotImages(current), snapshot) {
			return staleOperation(request.Target, "image versions changed during dependent cleanup")
		}
		if len(blockers) != 0 {
			return staleOperation(request.Target, "dependent machines changed during deletion")
		}
		return nil
	})
	if err != nil {
		// A durable removal can complete even when its acknowledgement is
		// lost. The store preserves the resolved versions in removed, so
		// confirm the catalog no longer resolves the target before completing
		// artifact cleanup instead of orphaning known managed storage.
		if len(removed) == 0 {
			return nil, err
		}
		_, _, inspectErr := s.Store.InspectImageRemoval(ctx, request.Target)
		if !errors.Is(inspectErr, identifier.ErrNotFound) {
			return nil, diagnostic.WithRelated(err, inspectErr)
		}
	}
	if err := s.removeArtifacts(ctx, removed, false); err != nil {
		return nil, err
	}
	return removed, nil
}

func (s ImageService) Prune(ctx context.Context) ([]domain.Image, error) {
	return s.PruneUnused(ctx, false)
}

// PruneUnused removes unused versions and their unreferenced artifacts. With
// all enabled, unused current versions are also eligible for removal.
func (s ImageService) PruneUnused(ctx context.Context, all bool) ([]domain.Image, error) {
	if s.Store == nil {
		return nil, invalidOperation("image store is unavailable")
	}
	if s.remove == nil || s.removeAll == nil {
		return nil, invalidOperation("image artifact cleanup is unavailable")
	}
	images, err := s.Store.InspectUnusedImagePrune(ctx, all)
	if err != nil {
		return nil, err
	}
	snapshot := snapshotImages(images)
	removed, err := s.Store.PruneUnusedImagesIf(ctx, all, func(current []domain.Image) error {
		if !reflect.DeepEqual(snapshotImages(current), snapshot) {
			return staleOperation("unused versions", "prunable image versions changed")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.removeArtifacts(ctx, removed, true); err != nil {
		return removed, err
	}
	return removed, nil
}

func (s ImageService) removeArtifacts(ctx context.Context, images []domain.Image, pruned bool) error {
	artifacts, err := s.Store.PruneImageArtifacts(ctx)
	if err != nil {
		return err
	}
	remaining, err := s.Store.ListImageArtifacts(ctx)
	if err != nil {
		return err
	}
	retainedPaths := make(map[string]struct{}, len(remaining))
	for _, artifact := range remaining {
		retainedPaths[artifact.DiskPath] = struct{}{}
	}
	metadata := make(map[string]domain.Image, len(images)*2)
	for _, image := range images {
		metadata[image.Hash] = image
		metadata[image.DiskPath] = image
	}
	removedPaths := make(map[string]struct{}, len(artifacts))
	for _, image := range artifacts {
		path := image.DiskPath
		if path == "" {
			continue
		}
		if _, removed := removedPaths[path]; removed {
			continue
		}
		if _, retained := retainedPaths[path]; retained {
			continue
		}
		if catalog, found := metadata[image.Hash]; found {
			image.ID, image.Tag, image.Version, image.CreatedAt = catalog.ID, catalog.Tag, catalog.Version, catalog.CreatedAt
		} else if catalog, found := metadata[path]; found {
			image.ID, image.Tag, image.Version, image.CreatedAt = catalog.ID, catalog.Tag, catalog.Version, catalog.CreatedAt
		}
		if image.Managed {
			expected := filepath.Join(s.Store.Dir(), "images", strings.TrimPrefix(image.Hash, "sha256:"))
			if filepath.Clean(filepath.Dir(path)) != filepath.Clean(expected) || !strings.HasPrefix(filepath.Base(path), "disk.") {
				return &diagnostic.Error{
					Code: diagnostic.CodeCorrupt, Summary: "managed image artifact failed deletion safety validation",
					Fields: []diagnostic.Field{{Label: "image", Value: image.Tag}, {Label: "hash", Value: image.Hash}, {Label: "recorded path", Value: path}, {Label: "expected directory", Value: expected}},
					Hint:   "inspect the state database and image storage; no artifact was removed",
				}
			}
			if err := action.Do(ctx, "remove managed image artifact", func() error {
				return s.removeAll(expected)
			}); err != nil {
				return deletedArtifactError(image, expected, pruned, err)
			}
		} else {
			err := action.Do(ctx, "remove legacy image artifact", func() error { return s.remove(path) })
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return deletedArtifactError(image, path, pruned, err)
			}
		}
		removedPaths[path] = struct{}{}
	}
	return nil
}

type ImageInUseError struct {
	Target   string
	Machines []identifier.Candidate
}

func (e *ImageInUseError) Error() string {
	return fmt.Sprintf("%s: %q is referenced by %d machine(s)", ErrImageInUse, e.Target, len(e.Machines))
}

func (e *ImageInUseError) Unwrap() error { return ErrImageInUse }

func imageInUseError(target string, blockers []identifier.Candidate) error {
	lines := make([]string, 0, len(blockers))
	for _, blocker := range blockers {
		lines = append(lines, fmt.Sprintf("%s  %s", shortReference(blocker.ID), blocker.Name))
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "image cannot be deleted while machines use it",
		Fields: []diagnostic.Field{{Label: "requested image", Value: target}, {Label: "dependent machines", Lines: lines}},
		Hint:   fmt.Sprintf("remove the machines first, or use 'vm rmi --force %s'", target),
		Cause:  &ImageInUseError{Target: target, Machines: append([]identifier.Candidate(nil), blockers...)},
	}
}

func invalidOperation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "image operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func staleOperation(target, change string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "image catalog changed during the operation",
		Fields: []diagnostic.Field{{Label: "image", Value: target}, {Label: "change", Value: change}},
		Hint:   "inspect the image catalog and retry the operation", Cause: ErrImageChanged,
	}
}

func deletedArtifactError(image domain.Image, path string, pruned bool, cause error) error {
	summary := "image was deleted but its artifact could not be removed"
	if pruned {
		summary = "image version was pruned but its artifact could not be removed"
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: summary,
		Fields: []diagnostic.Field{
			{Label: "image", Value: image.Tag}, {Label: "version", Value: strconv.FormatInt(image.Version, 10)},
			{Label: "hash", Value: image.Hash}, {Label: "orphaned path", Value: path},
		},
		Hint: "inspect and remove the orphaned directory manually", Cause: cause,
	}
}

func snapshotImages(images []domain.Image) []imageSnapshot {
	result := make([]imageSnapshot, len(images))
	for index, image := range images {
		result[index] = imageSnapshot{
			ID: image.ID, Tag: image.Tag, Hash: image.Hash, Version: image.Version,
			Current: image.Current, DiskPath: image.DiskPath, Managed: image.Managed,
		}
	}
	return result
}

func shortReference(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}
