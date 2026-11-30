// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/contextio"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/sparsefile"
)

func (s *Store) PublishImage(ctx context.Context, image domain.Image) (domain.Image, error) {
	return s.publishImage(ctx, image, nil, false)
}

func (s *Store) PublishImportedImage(ctx context.Context, image domain.Image, replace bool) (domain.Image, error) {
	return s.publishImage(ctx, image, &replace, false)
}

// PublishImageArtifact installs an immutable layer without adding a local image
// name. Layered imports use it for ancestors before publishing the selected top
// layer into the image catalog.
func (s *Store) PublishImageArtifact(ctx context.Context, image domain.Image) (domain.Image, error) {
	return s.publishImage(ctx, image, nil, true)
}

func (s *Store) publishImage(ctx context.Context, image domain.Image, replace *bool, artifactOnly bool) (_ domain.Image, returnErr error) {
	if err := ctx.Err(); err != nil {
		return domain.Image{}, err
	}
	source, err := os.Open(image.DiskPath)
	if err != nil {
		return domain.Image{}, builtArtifactError(image.DiskPath, "missing or unreadable", err)
	}
	sourceOpen := true
	defer func() {
		if sourceOpen {
			returnErr = diagnostic.WithRelated(returnErr, source.Close())
		}
	}()
	info, err := source.Stat()
	if err != nil {
		return domain.Image{}, builtArtifactError(image.DiskPath, "cannot be inspected", err)
	}
	if !info.Mode().IsRegular() {
		return domain.Image{}, builtArtifactError(image.DiskPath, "expected a regular file", nil)
	}
	if image.IdentityVersion == 0 {
		image.IdentityVersion = imageartifact.IdentityVersion
	}
	algorithm, err := imageartifact.ContentAlgorithm(image.IdentityVersion)
	if err != nil {
		return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image identity version is unsupported", Fields: []diagnostic.Field{{Label: "identity version", Value: fmt.Sprint(image.IdentityVersion)}}, Cause: err}
	}
	hasher, err := contentdigest.New(algorithm, info.Size())
	if err != nil {
		return domain.Image{}, builtArtifactError(image.DiskPath, "cannot be hashed", err)
	}
	imageStorage := filepath.Join(s.dir, "images")
	if err := action.Do(ctx, "create image storage directory", func() error {
		return os.MkdirAll(imageStorage, 0o700)
	}); err != nil {
		return domain.Image{}, fmt.Errorf("create image storage: %w", err)
	}
	temporary, err := action.DoValue(ctx, "create temporary image publication directory", func() (string, error) {
		return os.MkdirTemp(imageStorage, ".publish-")
	})
	if err != nil {
		if temporary != "" {
			err = diagnostic.WithRelated(err, action.Do(context.WithoutCancel(ctx), "remove unacknowledged image publication directory", func() error {
				return os.RemoveAll(temporary)
			}))
		}
		return domain.Image{}, fmt.Errorf("create temporary image storage: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			cleanupErr := action.Do(context.WithoutCancel(ctx), "remove temporary image publication directory", func() error {
				return os.RemoveAll(temporary)
			})
			if cleanupErr != nil {
				failure := imageStorageCleanupError(temporary, cleanupErr)
				if returnErr == nil {
					returnErr = failure
				} else {
					returnErr = diagnostic.WithRelated(returnErr, failure)
				}
			}
		}
	}()
	extension := strings.TrimPrefix(strings.ToLower(image.Format), ".")
	if extension == "" || strings.ContainsAny(extension, `/\\`) {
		extension = "disk"
	}
	temporaryDisk := filepath.Join(temporary, "disk."+extension)
	destination, err := os.OpenFile(temporaryDisk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- temporaryDisk is derived from the private store staging directory and a sanitized extension
	if err != nil {
		return domain.Image{}, fmt.Errorf("create immutable image artifact: %w", err)
	}
	sparseDestination := sparsefile.NewWriter(destination)
	written, copyErr := contextio.Copy(ctx, io.MultiWriter(sparseDestination, hasher), source)
	if copyErr == nil {
		copyErr = sparseDestination.Finish()
	}
	if closeErr := source.Close(); copyErr == nil {
		copyErr = closeErr
	} else if closeErr != nil {
		copyErr = errors.Join(copyErr, closeErr)
	}
	sourceOpen = false
	if copyErr == nil {
		copyErr = destination.Sync()
	}
	if closeErr := destination.Close(); copyErr == nil {
		copyErr = closeErr
	} else if closeErr != nil {
		copyErr = errors.Join(copyErr, closeErr)
	}
	if copyErr != nil {
		return domain.Image{}, fmt.Errorf("publish immutable image artifact: %w", copyErr)
	}
	image.SizeBytes = written
	image.ContentDigest, err = hasher.Sum()
	if err != nil {
		return domain.Image{}, fmt.Errorf("verify published image content: %w", err)
	}
	if image.IdentityVersion == imageartifact.IdentityVersion || image.IdentityVersion == imageartifact.CPUModelIdentityVersion || image.IdentityVersion == imageartifact.LayeredIdentityVersion || image.IdentityVersion == imageartifact.LegacyIdentityVersion {
		calculated, hashErr := imageartifact.Hash(image)
		if hashErr != nil {
			return domain.Image{}, hashErr
		}
		if image.Hash != "" && image.Hash != calculated {
			return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "image identity does not match its artifact", Fields: []diagnostic.Field{{Label: "expected hash", Value: image.Hash}, {Label: "observed hash", Value: calculated}}}
		}
		image.Hash = calculated
	} else if image.IdentityVersion != 1 || image.Hash == "" {
		return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image identity version is unsupported", Fields: []diagnostic.Field{{Label: "identity version", Value: fmt.Sprint(image.IdentityVersion)}}}
	}
	finalDirectory := filepath.Join(s.dir, "images", strings.TrimPrefix(image.Hash, "sha256:"))
	image.DiskPath = filepath.Join(finalDirectory, filepath.Base(temporaryDisk))
	image.Managed = true
	if err := action.Do(ctx, "sync temporary image publication", func() error {
		return syncDirectory(temporary)
	}); err != nil {
		return domain.Image{}, err
	}
	createdArtifact := false
	if err := action.Do(ctx, "publish immutable image artifact", func() error {
		return os.Rename(temporary, finalDirectory)
	}); err != nil {
		if _, statErr := os.Stat(finalDirectory); statErr != nil {
			return domain.Image{}, fmt.Errorf("publish image directory: %w", err)
		}
		if verifyErr := verifyDiskFile(ctx, image.DiskPath, image.SizeBytes, image.ContentDigest); verifyErr != nil {
			return domain.Image{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "existing image artifact conflicts with published content", Fields: []diagnostic.Field{{Label: "hash", Value: image.Hash}, {Label: "expected path", Value: image.DiskPath}}, Hint: "preserve the existing artifact and inspect the state directory", Cause: verifyErr}
		}
	} else {
		createdArtifact = true
		cleanup = false
	}
	if err := action.Do(ctx, "sync published image storage", func() error {
		return syncDirectory(imageStorage)
	}); err != nil {
		if createdArtifact {
			err = diagnostic.WithRelated(err, action.Do(context.WithoutCancel(ctx), "roll back published image artifact", func() error {
				return removePublishedImage(finalDirectory)
			}))
		}
		return domain.Image{}, err
	}
	var addErr error
	if artifactOnly {
		addErr = s.addImageArtifact(ctx, image)
	} else if replace == nil {
		addErr = s.addBuiltImage(ctx, image)
	} else {
		_, addErr = s.AddImportedImage(ctx, image, *replace)
	}
	if addErr != nil {
		if artifactOnly {
			if createdArtifact {
				addErr = diagnostic.WithRelated(addErr, action.Do(context.WithoutCancel(ctx), "roll back published image artifact", func() error {
					return removePublishedImage(finalDirectory)
				}))
			}
			return domain.Image{}, addErr
		}
		published, resolveErr := s.ResolveImage(ctx, image.Tag)
		if resolveErr == nil && published.ID == image.ID && published.Hash == image.Hash {
			return published, nil
		}
		if createdArtifact {
			addErr = diagnostic.WithRelated(addErr, action.Do(context.WithoutCancel(ctx), "roll back published image artifact", func() error {
				return removePublishedImage(finalDirectory)
			}))
		}
		return domain.Image{}, addErr
	}
	if artifactOnly {
		return image, nil
	}
	published, err := s.ResolveImage(ctx, image.Tag)
	if err != nil {
		return domain.Image{}, fmt.Errorf("resolve published image: %w", err)
	}
	return published, nil
}

func (s *Store) addImageArtifact(ctx context.Context, image domain.Image) error {
	return s.write(ctx, "add image artifact state", func(conn *sql.Conn) error {
		if err := validateImageArtifactCollision(ctx, conn, image); err != nil {
			return err
		}
		if err := insertImageArtifact(ctx, conn, image); err != nil {
			return fmt.Errorf("add image artifact %q: %w", image.Hash, err)
		}
		return nil
	})
}

func verifyDiskFile(ctx context.Context, path string, expectedSize int64, expectedDigest string) error {
	algorithm, err := contentdigest.Algorithm(expectedDigest)
	if err != nil {
		return err
	}
	size, digest, err := contentdigest.File(ctx, path, algorithm)
	if err != nil {
		return err
	}
	if size != expectedSize || digest != expectedDigest {
		return fmt.Errorf("disk content is %d bytes with digest %s", size, digest)
	}
	return nil
}

func (s *Store) VerifyImage(image domain.Image) error {
	return s.VerifyImageContext(context.Background(), image)
}

// VerifyImageContext verifies one image artifact while observing request
// cancellation between disk reads.
func (s *Store) VerifyImageContext(ctx context.Context, image domain.Image) error {
	if !image.Managed {
		info, err := os.Stat(image.DiskPath)
		if err != nil {
			return imageArtifactUnavailable(image, "legacy image artifact is unavailable", "restore the legacy image file or recreate the image", err)
		}
		if !info.Mode().IsRegular() {
			return imageArtifactUnavailable(image, "legacy image artifact has the wrong type", "restore the legacy image file or recreate the image", nil)
		}
		return nil
	}
	algorithm, err := contentdigest.Algorithm(image.ContentDigest)
	if err != nil {
		return imageArtifactUnavailable(image, "managed image artifact could not be verified", "rebuild the image or recreate this version", err)
	}
	size, digest, err := contentdigest.File(ctx, image.DiskPath, algorithm)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "managed image artifact verification timed out", Fields: imageArtifactFields(image), Cause: err}
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return imageArtifactUnavailable(image, "managed image artifact is unavailable", "rebuild the image or recreate this version", err)
		}
		return imageArtifactUnavailable(image, "managed image artifact could not be verified", "rebuild the image or recreate this version", err)
	}
	if size != image.SizeBytes || digest != image.ContentDigest {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "managed image artifact failed integrity verification", Fields: []diagnostic.Field{{Label: "image", Value: image.Tag}, {Label: "version", Value: fmt.Sprint(image.Version)}, {Label: "hash", Value: image.Hash}, {Label: "expected path", Value: image.DiskPath}, {Label: "expected size", Value: fmt.Sprint(image.SizeBytes)}, {Label: "observed size", Value: fmt.Sprint(size)}, {Label: "expected digest", Value: image.ContentDigest}, {Label: "observed digest", Value: digest}}, Hint: "rebuild the image or recreate this version"}
	}
	return nil
}

func (s *Store) VerifyMachineImage(ctx context.Context, machine domain.Machine) error {
	if machine.BackingImageID == "" {
		return nil
	}
	images, err := s.ListImages(ctx)
	if err != nil {
		return err
	}
	for _, image := range images {
		if image.ID == machine.BackingImageID {
			chain, err := s.ResolveImageChain(ctx, image)
			if err != nil {
				return err
			}
			for _, artifact := range chain {
				if err := s.VerifyImageContext(ctx, artifact); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "machine backing image record is missing", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "image hash", Value: machine.BackingImageHash}}, Hint: "restore the image state record or recreate the machine"}
}

func builtArtifactError(path, problem string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "built image artifact is invalid", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "problem", Value: problem}}, Hint: "inspect the image builder output", Cause: cause}
}

func imageArtifactUnavailable(image domain.Image, summary, hint string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: imageArtifactFields(image), Hint: hint, Cause: cause}
}

func imageArtifactFields(image domain.Image) []diagnostic.Field {
	return []diagnostic.Field{{Label: "image", Value: image.Tag}, {Label: "version", Value: fmt.Sprint(image.Version)}, {Label: "hash", Value: image.Hash}, {Label: "expected path", Value: image.DiskPath}}
}

func syncDirectory(path string) error {
	directory, err := os.Open(path) // #nosec G304 -- path is the managed image store directory being durably synchronized
	if err != nil {
		return fmt.Errorf("open image storage for sync: %w", err)
	}
	syncErr := directory.Sync()
	if errors.Is(syncErr, os.ErrInvalid) {
		syncErr = nil
	}
	closeErr := directory.Close()
	if syncErr != nil {
		return errors.Join(fmt.Errorf("sync image storage: %w", syncErr), closeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close image storage after sync: %w", closeErr)
	}
	return nil
}

func imageStorageCleanupError(path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "temporary image storage could not be removed", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: cause}
}

func removePublishedImage(path string) error {
	if err := os.RemoveAll(path); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "published image rollback failed", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "possible artifact state", Value: "present without saved image state"}}, Hint: "inspect image storage before retrying", Cause: err}
	}
	return nil
}
