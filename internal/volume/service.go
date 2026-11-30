// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package volume owns durable raw block-image lifecycle. It never partitions,
// formats, or mounts a volume.
package volume

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

const blockFileName = "disk.raw"

type Store interface {
	Dir() string
	ListVolumes(context.Context) ([]domain.Volume, error)
	ResolveVolume(context.Context, string) (domain.Volume, error)
	AddVolume(context.Context, domain.Volume) error
	CompareAndSwapVolumePhase(context.Context, string, domain.VolumePhase, domain.VolumePhase) (domain.Volume, error)
	BeginVolumeRemoval(context.Context, string) (domain.Volume, error)
	BeginMediaVolumeRemoval(context.Context, string, string, string) (domain.Volume, error)
	BeginDeviceMediaVolumeRemoval(context.Context, string, string) (domain.Volume, error)
	AbortMediaVolumeCreation(context.Context, string) error
	RemoveDeletingVolume(context.Context, string) error
}

type Service struct {
	Store Store
}

func NewService(store Store) Service { return Service{Store: store} }

func Path(stateDir, id string) (string, error) {
	stateDir = filepath.Clean(strings.TrimSpace(stateDir))
	if stateDir == "." || !filepath.IsAbs(stateDir) {
		return "", invalidOperation("state directory is unavailable")
	}
	if id == "" || filepath.Base(id) != id || id == "." || id == ".." || strings.ContainsAny(id, "\\\x00") {
		return "", invalidOperation("volume identity is unsafe")
	}
	return filepath.Join(stateDir, "volumes", id, blockFileName), nil
}

// Ensure resumes an interrupted creation or creates a fresh sparse raw file.
func (s Service) Ensure(ctx context.Context, requested domain.Volume) (domain.Volume, error) {
	if s.Store == nil {
		return domain.Volume{}, invalidOperation("volume store is unavailable")
	}
	if requested.Type == "" {
		requested.Type = domain.VolumeTypeData
	}
	if requested.ID == "" || requested.Name == "" || requested.Type != domain.VolumeTypeData || requested.SizeBytes <= 0 ||
		(requested.Phase != domain.VolumeCreating && requested.Phase != domain.VolumeReady) {
		return domain.Volume{}, invalidOperation("volume creation request is incomplete")
	}
	expectedPath, err := Path(s.Store.Dir(), requested.ID)
	if err != nil {
		return domain.Volume{}, err
	}
	if requested.Path == "" {
		requested.Path = expectedPath
	}
	if requested.Path != expectedPath {
		return domain.Volume{}, invalidOperation("volume storage target changed")
	}

	volume, err := s.Store.ResolveVolume(ctx, requested.Name)
	if errors.Is(err, identifier.ErrNotFound) {
		if requested.Phase != domain.VolumeCreating {
			return domain.Volume{}, invalidOperation("saved volume is unavailable")
		}
		if err := s.Store.AddVolume(ctx, requested); err != nil {
			return domain.Volume{}, err
		}
		volume = requested
	} else if err != nil {
		return domain.Volume{}, err
	}
	if volume.ID != requested.ID || volume.Name != requested.Name || volume.Path != requested.Path ||
		volume.Type != requested.Type || volume.SizeBytes != requested.SizeBytes || volume.Stack != requested.Stack {
		return domain.Volume{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "saved volume does not match the requested creation",
			Fields: []diagnostic.Field{{Label: "volume", Value: requested.Name}},
			Hint:   "inspect the saved volume before retrying",
		}
	}
	if volume.Phase == domain.VolumeDeleting {
		return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "volume deletion is in progress", Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}}, Hint: "finish deleting the volume before recreating it"}
	}
	if volume.Phase == domain.VolumeReady {
		if err := validateBlockFile(volume); err != nil {
			return domain.Volume{}, err
		}
		return volume, nil
	}
	if err := action.Do(ctx, "create volume storage directory", func() error {
		return os.MkdirAll(filepath.Dir(volume.Path), 0o700)
	}); err != nil {
		return domain.Volume{}, storageError(volume, "create storage directory", err)
	}
	if err := action.Do(ctx, "create sparse volume block file", func() error {
		return createSparseBlockFile(volume)
	}); err != nil {
		return domain.Volume{}, storageError(volume, "create sparse block file", err)
	}
	ready, err := s.Store.CompareAndSwapVolumePhase(ctx, volume.ID, domain.VolumeCreating, domain.VolumeReady)
	if err != nil {
		return domain.Volume{}, err
	}
	return ready, nil
}

// Import stores an opaque, whole block image and verifies its declared SHA-256
// before making the media volume ready. It never interprets a partition table,
// filesystem, label, or path inside the uploaded bytes.
func (s Service) Import(ctx context.Context, requested domain.Volume, source io.Reader) (domain.Volume, error) {
	if s.Store == nil {
		return domain.Volume{}, invalidOperation("volume store is unavailable")
	}
	if source == nil || requested.ID == "" || requested.Name == "" ||
		requested.Type != domain.VolumeTypeMedia || requested.SizeBytes <= 0 ||
		requested.Phase != domain.VolumeCreating || !validSHA256(requested.ContentSHA256) {
		return domain.Volume{}, invalidOperation("virtual media import request is incomplete")
	}
	if err := requested.ValidateMediaOwnership(); err != nil {
		return domain.Volume{}, err
	}
	expectedPath, err := Path(s.Store.Dir(), requested.ID)
	if err != nil {
		return domain.Volume{}, err
	}
	if requested.Path == "" {
		requested.Path = expectedPath
	}
	if requested.Path != expectedPath {
		return domain.Volume{}, invalidOperation("volume storage target changed")
	}

	mediaVolume, err := s.Store.ResolveVolume(ctx, requested.Name)
	if errors.Is(err, identifier.ErrNotFound) {
		if err := s.Store.AddVolume(ctx, requested); err != nil {
			return domain.Volume{}, err
		}
		mediaVolume = requested
	} else if err != nil {
		return domain.Volume{}, err
	}
	if !sameMediaImport(mediaVolume, requested) {
		return domain.Volume{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "saved virtual media does not match the requested upload",
			Fields: []diagnostic.Field{{Label: "volume", Value: requested.Name}},
			Hint:   "list the managed media and retry with a new upload",
		}
	}
	if mediaVolume.Phase == domain.VolumeDeleting {
		return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "virtual media deletion is in progress", Fields: []diagnostic.Field{{Label: "volume", Value: mediaVolume.Name}}}
	}
	if mediaVolume.Phase == domain.VolumeReady {
		if err := validateImportedBlockFile(ctx, mediaVolume); err != nil {
			return domain.Volume{}, err
		}
		return mediaVolume, nil
	}
	if err := action.Do(ctx, "create virtual media storage directory", func() error {
		return os.MkdirAll(filepath.Dir(mediaVolume.Path), 0o700)
	}); err != nil {
		return domain.Volume{}, s.abortImport(ctx, mediaVolume, storageError(mediaVolume, "create storage directory", err))
	}
	if err := action.Do(ctx, "store uploaded virtual media block image", func() error {
		return importBlockFile(ctx, mediaVolume, contextReader{ctx: ctx, source: source})
	}); err != nil {
		var mismatch *checksumMismatchError
		if errors.As(err, &mismatch) {
			failure := &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "virtual media checksum does not match the upload",
				Fields: []diagnostic.Field{{Label: "expected SHA-256", Value: mediaVolume.ContentSHA256}, {Label: "received SHA-256", Value: mismatch.received}},
				Hint:   "retry the upload with the SHA-256 of the exact image bytes", Cause: err,
			}
			return domain.Volume{}, s.abortImport(ctx, mediaVolume, failure)
		}
		return domain.Volume{}, s.abortImport(ctx, mediaVolume, storageError(mediaVolume, "store uploaded block image", err))
	}
	ready, err := s.Store.CompareAndSwapVolumePhase(ctx, mediaVolume.ID, domain.VolumeCreating, domain.VolumeReady)
	if err != nil {
		return domain.Volume{}, s.abortImport(ctx, mediaVolume, err)
	}
	return ready, nil
}

func sameMediaImport(saved, requested domain.Volume) bool {
	return saved.ID == requested.ID && saved.Name == requested.Name && saved.Type == requested.Type &&
		saved.Path == requested.Path && saved.SizeBytes == requested.SizeBytes &&
		saved.ContentSHA256 == requested.ContentSHA256 &&
		saved.OwnerBMCMachineID == requested.OwnerBMCMachineID && saved.OwnerTargetID == requested.OwnerTargetID &&
		((saved.OwnerDevice == nil && requested.OwnerDevice == nil) ||
			(saved.OwnerDevice != nil && requested.OwnerDevice != nil && *saved.OwnerDevice == *requested.OwnerDevice))
}

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}

type checksumMismatchError struct{ received string }

func (e *checksumMismatchError) Error() string {
	return "uploaded virtual media SHA-256 was " + e.received
}

func validSHA256(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && value == strings.ToLower(value)
}

func importBlockFile(ctx context.Context, volume domain.Volume, source io.Reader) (returnErr error) {
	if _, err := os.Lstat(volume.Path); err == nil {
		return validateImportedBlockFile(ctx, volume)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary := volume.Path + ".upload"
	if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- path is derived from the state directory and volume UUID
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, file.Close())
		}
		if returnErr != nil {
			removeErr := os.Remove(temporary)
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				returnErr = errors.Join(returnErr, removeErr)
			}
		}
	}()
	hash := sha256.New()
	written, err := io.CopyN(io.MultiWriter(file, hash), source, volume.SizeBytes)
	if err != nil {
		return fmt.Errorf("copy %d of %d virtual media bytes: %w", written, volume.SizeBytes, err)
	}
	// Device streams use EOF as their explicit commit marker. BMC uploads are
	// length-delimited by the protocol adapter before reaching this importer.
	var extra [1]byte
	if n, err := source.Read(extra[:]); n != 0 || err != io.EOF {
		if err == nil {
			err = errors.New("extra upload data or missing commit marker")
		}
		return fmt.Errorf("virtual media upload did not end at its declared size: %w", err)
	}
	received := hex.EncodeToString(hash.Sum(nil))
	if received != volume.ContentSHA256 {
		return &checksumMismatchError{received: received}
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	closed = true
	if err := os.Chmod(temporary, 0o400); err != nil {
		return err
	}
	if err := os.Rename(temporary, volume.Path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(volume.Path))
	if err != nil {
		return err
	}
	if err := errors.Join(directory.Sync(), directory.Close()); err != nil {
		return err
	}
	// Persist the volume directory and, on the first upload, the volumes
	// directory itself before publishing ready in the database.
	for _, path := range []string{filepath.Dir(filepath.Dir(volume.Path)), filepath.Dir(filepath.Dir(filepath.Dir(volume.Path)))} {
		parent, err := os.Open(path) // #nosec G304 -- validated volume storage parents
		if err != nil {
			return err
		}
		if err := errors.Join(parent.Sync(), parent.Close()); err != nil {
			return err
		}
	}
	return nil
}

func validateImportedBlockFile(ctx context.Context, volume domain.Volume) (returnErr error) {
	if err := validateBlockFile(volume); err != nil {
		return err
	}
	info, err := os.Lstat(volume.Path)
	if err != nil {
		return storageError(volume, "inspect uploaded block image", err)
	}
	if info.Mode().Perm()&0077 != 0 {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "virtual media block image permissions changed", Fields: []diagnostic.Field{{Label: "volume", Value: volume.ID}, {Label: "expected access", Value: "owner only"}}}
	}
	file, err := os.Open(volume.Path) // #nosec G304 -- saved path is validated against the state directory before import
	if err != nil {
		return storageError(volume, "open uploaded block image", err)
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	hash := sha256.New()
	if _, err := io.Copy(hash, contextReader{ctx: ctx, source: file}); err != nil {
		return storageError(volume, "verify uploaded block image", err)
	}
	received := hex.EncodeToString(hash.Sum(nil))
	if received != volume.ContentSHA256 {
		return &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "virtual media block image checksum does not match saved state",
			Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}, {Label: "expected SHA-256", Value: volume.ContentSHA256}, {Label: "received SHA-256", Value: received}},
			Hint:   "destroy and upload the virtual media again",
		}
	}
	return nil
}

// ValidateMedia checks the saved immutable image, including migrated device
// paths. Owner-specific authorization belongs to the calling media policy.
func (s Service) ValidateMedia(ctx context.Context, id string) (domain.Volume, error) {
	media, err := s.ResolveMedia(ctx, id)
	if err != nil {
		return domain.Volume{}, err
	}
	if err := validateImportedBlockFile(ctx, media); err != nil {
		return domain.Volume{}, err
	}
	return media, ctx.Err()
}

// ResolveMedia validates the saved storage identity without rehashing content.
func (s Service) ResolveMedia(ctx context.Context, id string) (domain.Volume, error) {
	media, err := s.Store.ResolveVolume(ctx, id)
	if err != nil {
		return domain.Volume{}, err
	}
	if media.Type != domain.VolumeTypeMedia || media.Phase != domain.VolumeReady {
		return domain.Volume{}, invalidOperation("selected media is not ready")
	}
	if err := s.validateStoragePath(media); err != nil {
		return domain.Volume{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Volume{}, err
	}
	return media, ctx.Err()
}

func (s Service) abortImport(ctx context.Context, volume domain.Volume, primary error) error {
	cleanupCtx := context.WithoutCancel(ctx)
	// A failed acknowledgement can follow a committed transition to ready.
	// Preserve that image: recovery must inspect durable state, not infer a
	// failed upload from the caller's error alone.
	current, err := s.Store.ResolveVolume(cleanupCtx, volume.ID)
	if errors.Is(err, identifier.ErrNotFound) {
		return primary
	}
	if err != nil {
		return diagnostic.WithRelated(primary, err)
	}
	if current.Phase != domain.VolumeCreating {
		return primary
	}
	if !sameMediaImport(current, volume) {
		return diagnostic.WithRelated(primary, invalidOperation("saved media ownership changed during upload cleanup"))
	}
	removeErr := action.Do(cleanupCtx, "remove rejected virtual media storage", func() error {
		return removeVolumeStorage(volume)
	})
	if removeErr != nil {
		// Retain the creating intent whenever storage cleanup is incomplete.
		// Startup reconciliation needs that durable owner in order to find and
		// remove an upload directory left behind by an interrupted request.
		return diagnostic.WithRelated(primary, removeErr)
	}
	stateErr := s.Store.AbortMediaVolumeCreation(cleanupCtx, volume.ID)
	if errors.Is(stateErr, identifier.ErrNotFound) {
		stateErr = nil
	}
	if stateErr != nil {
		return diagnostic.WithRelated(primary, stateErr)
	}
	return primary
}

func createSparseBlockFile(volume domain.Volume) (returnErr error) {
	if info, err := os.Lstat(volume.Path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("existing volume path is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(volume.Path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- path is derived from the state directory and volume UUID
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, closeErr)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if err := file.Truncate(volume.SizeBytes); err != nil {
		return err
	}
	return file.Sync()
}

func validateBlockFile(volume domain.Volume) error {
	info, err := os.Lstat(volume.Path)
	if err != nil {
		return storageError(volume, "inspect block file", err)
	}
	if !info.Mode().IsRegular() || info.Size() != volume.SizeBytes {
		return &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "volume block file does not match saved state",
			Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}, {Label: "expected path", Value: volume.Path}, {Label: "expected size", Value: fmt.Sprintf("%d bytes", volume.SizeBytes)}},
			Hint:   "restore the volume block file before retrying",
		}
	}
	return nil
}

// Destroy records deletion intent before removing the exact UUID-owned path.
func (s Service) Destroy(ctx context.Context, target string) (domain.Volume, error) {
	if s.Store == nil {
		return domain.Volume{}, invalidOperation("volume store is unavailable")
	}
	volume, err := s.Store.BeginVolumeRemoval(ctx, target)
	if err != nil {
		return domain.Volume{}, err
	}
	return s.destroyRecorded(ctx, volume)
}

func (s Service) DestroyMedia(ctx context.Context, bmcMachineID, targetMachineID, volumeID string) (domain.Volume, error) {
	if s.Store == nil {
		return domain.Volume{}, invalidOperation("volume store is unavailable")
	}
	mediaVolume, err := s.Store.BeginMediaVolumeRemoval(ctx, bmcMachineID, targetMachineID, volumeID)
	if err != nil {
		return domain.Volume{}, err
	}
	return s.destroyRecorded(ctx, mediaVolume)
}

// DestroyDeviceMedia requires the caller to hold the target operation claim.
func (s Service) DestroyDeviceMedia(ctx context.Context, target, id string) (domain.Volume, error) {
	media, err := s.Store.BeginDeviceMediaVolumeRemoval(ctx, target, id)
	if err != nil {
		return domain.Volume{}, err
	}
	return s.destroyRecorded(ctx, media)
}

func (s Service) validateStoragePath(volume domain.Volume) error {
	expected, err := Path(s.Store.Dir(), volume.ID)
	if err != nil {
		return err
	}
	if volume.Path == expected {
		return nil
	}
	return invalidOperation("saved volume storage target is unsafe")
}

func (s Service) destroyRecorded(ctx context.Context, volume domain.Volume) (domain.Volume, error) {
	if err := s.validateStoragePath(volume); err != nil {
		return domain.Volume{}, err
	}
	if err := action.Do(ctx, "remove volume block storage", func() error {
		return removeVolumeStorage(volume)
	}); err != nil {
		return domain.Volume{}, storageError(volume, "remove block storage", err)
	}
	if err := s.Store.RemoveDeletingVolume(ctx, volume.ID); err != nil {
		return domain.Volume{}, err
	}
	return volume, nil
}

// removeVolumeStorage persists payload removal before the catalog loses the
// owner. A retry can still resolve ownership entirely from the database.
func removeVolumeStorage(volume domain.Volume) error {
	directory := filepath.Dir(volume.Path)
	if err := os.RemoveAll(directory); err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(directory)) // #nosec G304 -- validated volume storage path
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(parent.Sync(), parent.Close())
}

func storageError(volume domain.Volume, stage string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "volume storage operation failed",
		Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}, {Label: "stage", Value: stage}, {Label: "expected path", Value: volume.Path}},
		Hint:   "inspect the volume path and retry", Cause: cause,
	}
}

func invalidOperation(problem string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "volume operation is unavailable", Fields: []diagnostic.Field{{Label: "problem", Value: problem}}}
}
