// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type DiskImages interface {
	Compare(context.Context, string, string) error
	Inspect(context.Context, string) (qemuimg.Info, error)
	Rebase(context.Context, qemuimg.RebaseRequest) error
	CreateOverlay(context.Context, qemuimg.OverlayRequest) error
}

func (s Service) diskImages() DiskImages {
	if s.Disks != nil {
		return s.Disks
	}
	return qemuimg.NewLive()
}

func validBaseHash(hash string) bool {
	if !strings.HasPrefix(hash, "sha256:") {
		return false
	}
	value := strings.TrimPrefix(hash, "sha256:")
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == value
}

func (s Service) resolveBase(ctx context.Context, hash, arch string) (domain.Image, error) {
	return s.resolveBaseWithVerifier(ctx, hash, arch, s.Store.VerifyImageContext)
}

// uniqueImageVerifier is scoped to one serial preflight. Only successful checks
// are reused, and different paths or integrity expectations require a new check.
func uniqueImageVerifier(verify func(context.Context, domain.Image) error) func(context.Context, domain.Image) error {
	type identity struct {
		hash, path, digest string
		size               int64
		managed            bool
	}
	verified := make(map[identity]struct{})
	return func(ctx context.Context, image domain.Image) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := identity{image.Hash, image.DiskPath, image.ContentDigest, image.SizeBytes, image.Managed}
		if _, ok := verified[key]; ok {
			return nil
		}
		if err := verify(ctx, image); err != nil {
			return err
		}
		verified[key] = struct{}{}
		return nil
	}
}

func (s Service) resolveBaseWithVerifier(ctx context.Context, hash, arch string, verify func(context.Context, domain.Image) error) (domain.Image, error) {
	if !validBaseHash(hash) {
		return domain.Image{}, failure("checkpoint has no pinned base image", nil)
	}
	image, err := s.Store.ResolveImage(ctx, hash)
	if err != nil {
		return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "checkpoint base image is unavailable", Fields: []diagnostic.Field{{Label: "image hash", Value: hash}}, Hint: "pull or import the exact base image and its parent chain before retrying", Cause: err}
	}
	if image.Hash != hash || !image.Managed || image.Format != "qcow2" || image.Arch != arch {
		return domain.Image{}, failure("checkpoint base image is incompatible", fmt.Errorf("image %s, architecture %s", hash, arch))
	}
	chain, err := s.Store.ResolveImageChain(ctx, image)
	if err != nil {
		return domain.Image{}, err
	}
	for _, parent := range chain {
		if err := verify(ctx, parent); err != nil {
			return domain.Image{}, err
		}
	}
	return image, nil
}

// An intentionally unresolved, digest-derived reference makes the serialized
// overlay independent of source-host paths. Restore binds it only after verifying
// the exact managed image and its full parent chain.
func baseReference(hash string) string {
	return filepath.Join(".base", strings.TrimPrefix(hash, "sha256:"), "disk.qcow2")
}

func (s Service) canonicalizeOverlay(ctx context.Context, path string, parent domain.Image) error {
	info, err := s.diskImages().Inspect(ctx, path)
	if err != nil {
		return failure("captured overlay cannot be inspected", err)
	}
	if info.Format != "qcow2" || filepath.Clean(info.FullBackingFilename) != filepath.Clean(parent.DiskPath) || info.VirtualSizeBytes < parent.VirtualSizeBytes {
		return failure("captured overlay does not reference the pinned base image", fmt.Errorf("image %s", parent.Hash))
	}
	if err := s.diskImages().Rebase(ctx, qemuimg.RebaseRequest{Path: path, Format: "qcow2", BackingFormat: "qcow2", BackingPath: baseReference(parent.Hash), Unsafe: true}); err != nil {
		return failure("captured overlay backing reference cannot be recorded", err)
	}
	return nil
}

func (s Service) restoreOverlay(ctx context.Context, path string, parent domain.Image) error {
	info, err := s.diskImages().Inspect(ctx, path)
	if err != nil {
		return failure("checkpoint overlay cannot be inspected", err)
	}
	if info.Format != "qcow2" || info.BackingFilename != baseReference(parent.Hash) || info.VirtualSizeBytes < parent.VirtualSizeBytes {
		return failure("checkpoint overlay backing reference does not match its pinned base", fmt.Errorf("image %s", parent.Hash))
	}
	if err := s.diskImages().Rebase(ctx, qemuimg.RebaseRequest{Path: path, Format: "qcow2", BackingFormat: "qcow2", BackingPath: parent.DiskPath, Unsafe: true}); err != nil {
		return failure("checkpoint overlay cannot be connected to its base image", err)
	}
	return nil
}
