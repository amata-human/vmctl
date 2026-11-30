// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package media owns managed boot media for BMC and native-device callers.
// Upload, boot resolution, recovery and cleanup share one content lifecycle.
package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
)

const MaximumUploadBytes int64 = 4 << 30

type Store interface {
	ValidateMediaBoot(context.Context, string, domain.MediaBootSelection) (domain.Volume, error)
	vmvolume.Store
	ListMediaVolumes(context.Context, string, string) ([]domain.Volume, error)
	ListMediaVolumesOwnedByMachine(context.Context, string) ([]domain.Volume, error)
	InsertMediaVolume(context.Context, string, string, string) (domain.Volume, error)
	EjectMediaVolume(context.Context, string, string, string) (domain.Volume, error)
	ListPowerBindings(context.Context) ([]domain.PowerBinding, error)
	ConfigurePowerBinding(context.Context, string, string, time.Time) error
	TryClaimMachineOperation(context.Context, string) (func() error, bool, error)
}

type Service struct {
	Store   Store
	Volumes vmvolume.Service
	NewID   func() (string, error)
	Now     func() time.Time
}

func NewService(store Store) Service {
	return Service{Store: store, Volumes: vmvolume.NewService(store), NewID: identifier.New, Now: time.Now}
}

func (s Service) Create(ctx context.Context, binding domain.PowerBinding, sizeBytes int64, contentSHA256 string, source io.Reader) (domain.Volume, error) {
	if binding.BMCMachineID == "" || binding.TargetMachineID == "" {
		return domain.Volume{}, invalid("virtual media upload is incomplete")
	}
	return s.Import(ctx, domain.Volume{OwnerBMCMachineID: binding.BMCMachineID, OwnerTargetID: binding.TargetMachineID, SizeBytes: sizeBytes, ContentSHA256: contentSHA256}, source)
}

// Import accepts opaque bytes with daemon-resolved ownership. Callers hold the
// target operation claim; native-device EOF is its explicit upload commit.
func (s Service) Import(ctx context.Context, requested domain.Volume, source io.Reader) (domain.Volume, error) {
	if s.Store == nil || s.NewID == nil || s.Now == nil {
		return domain.Volume{}, unavailable("virtual media service is not configured")
	}
	if source == nil || requested.SizeBytes <= 0 {
		return domain.Volume{}, invalid("virtual media upload is incomplete")
	}
	if requested.SizeBytes > MaximumUploadBytes {
		return domain.Volume{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "virtual media upload is too large",
			Fields: []diagnostic.Field{
				{Label: "maximum size", Value: fmt.Sprintf("%d bytes", MaximumUploadBytes)},
				{Label: "received size", Value: fmt.Sprintf("%d bytes", requested.SizeBytes)},
			},
		}
	}
	id, err := s.NewID()
	if err != nil {
		return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "virtual media identity cannot be created", Cause: err}
	}
	v := domain.Volume{
		ID: id, Name: "media-" + shortID(id), Type: domain.VolumeTypeMedia,
		Phase: domain.VolumeCreating, SizeBytes: requested.SizeBytes,
		ContentSHA256:     strings.ToLower(requested.ContentSHA256),
		OwnerBMCMachineID: requested.OwnerBMCMachineID, OwnerTargetID: requested.OwnerTargetID,
		OwnerDevice: requested.BootSelection().OwnerDevice, CreatedAt: s.Now().UTC(),
	}
	if err := v.ValidateMediaOwnership(); err != nil {
		return domain.Volume{}, err
	}
	return s.Volumes.Import(ctx, v, source)
}

// ResolveBoot validates current ownership and immutable bytes and returns the
// same read-only attachment for either caller. No caller supplies a host path.
func (s Service) ResolveBoot(ctx context.Context, target string, selection domain.MediaBootSelection) (domain.VolumeAttachment, error) {
	if err := s.ValidateBoot(ctx, target, selection); err != nil {
		return domain.VolumeAttachment{}, err
	}
	v, err := s.Volumes.ValidateMedia(ctx, selection.MediaID)
	if err != nil {
		return domain.VolumeAttachment{}, err
	}
	return v.BootAttachment(), nil
}

// ValidateBoot is also the execution fence immediately before CPUs run.
func (s Service) ValidateBoot(ctx context.Context, target string, selection domain.MediaBootSelection) error {
	if s.Store == nil {
		return unavailable("virtual media store is unavailable")
	}
	_, err := s.Store.ValidateMediaBoot(ctx, target, selection)
	return err
}

// ReplaceDeviceMedia removes only the old device upload. BMC slots are not
// affected by a native-device request. The target operation claim is held.
func (s Service) ReplaceDeviceMedia(ctx context.Context, target string) error {
	volumes, err := s.Store.ListMediaVolumesOwnedByMachine(ctx, target)
	if err != nil {
		return err
	}
	for _, v := range volumes {
		if v.OwnerDevice != nil && v.OwnerTargetID == target {
			if _, err := s.Volumes.DestroyDeviceMedia(ctx, target, v.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s Service) List(ctx context.Context, binding domain.PowerBinding) ([]domain.Volume, error) {
	if s.Store == nil {
		return nil, unavailable("virtual media store is unavailable")
	}
	return s.Store.ListMediaVolumes(ctx, binding.BMCMachineID, binding.TargetMachineID)
}

func (s Service) Insert(ctx context.Context, binding domain.PowerBinding, volumeID string) (domain.Volume, error) {
	if s.Store == nil {
		return domain.Volume{}, unavailable("virtual media store is unavailable")
	}
	return s.Store.InsertMediaVolume(ctx, binding.BMCMachineID, binding.TargetMachineID, volumeID)
}

func (s Service) Eject(ctx context.Context, binding domain.PowerBinding, volumeID string) (domain.Volume, error) {
	if s.Store == nil {
		return domain.Volume{}, unavailable("virtual media store is unavailable")
	}
	return s.Store.EjectMediaVolume(ctx, binding.BMCMachineID, binding.TargetMachineID, volumeID)
}

func (s Service) Destroy(ctx context.Context, binding domain.PowerBinding, volumeID string) (domain.Volume, error) {
	return s.Volumes.DestroyMedia(ctx, binding.BMCMachineID, binding.TargetMachineID, volumeID)
}

// Reconcile removes uploads and deletions that did not reach a durable ready
// or absent state before the daemon stopped.
func (s Service) Reconcile(ctx context.Context) error {
	if s.Store == nil {
		return unavailable("virtual media store is unavailable")
	}
	volumes, err := s.Store.ListVolumes(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, mediaVolume := range volumes {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if mediaVolume.Type != domain.VolumeTypeMedia || mediaVolume.Phase == domain.VolumeReady {
			continue
		}
		if err := s.ReconcileVolume(ctx, mediaVolume); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// ReconcileVolume attempts cleanup of one interrupted media operation.
func (s Service) ReconcileVolume(ctx context.Context, volume domain.Volume) (returnErr error) {
	// Uploads and BMC media mutations hold the target's operation claim.
	// A creating record is only abandoned when no such operation owns it.
	release, acquired, err := s.Store.TryClaimMachineOperation(ctx, volume.OwnerTargetID)
	if err != nil || !acquired {
		return err
	}
	defer func() {
		if err := release(); err != nil {
			if returnErr == nil {
				returnErr = err
			} else {
				returnErr = diagnostic.WithRelated(returnErr, err)
			}
		}
	}()
	volumes, err := s.Store.ListMediaVolumesOwnedByMachine(ctx, volume.OwnerTargetID)
	if err != nil {
		return err
	}
	for _, current := range volumes {
		if current.ID != volume.ID || current.Phase == domain.VolumeReady {
			continue
		}
		if current.OwnerDevice != nil {
			_, err := s.Volumes.DestroyDeviceMedia(ctx, current.OwnerTargetID, current.ID)
			return err
		}
		binding := domain.PowerBinding{BMCMachineID: current.OwnerBMCMachineID, TargetMachineID: current.OwnerTargetID}
		_, err := s.Destroy(ctx, binding, current.ID)
		return err
	}
	return nil
}

// DestroyOwnedByMachine removes every virtual-media volume whose exact owner
// pair contains machineID. It runs before machine state is removed, so backing
// storage is not orphaned by foreign-key cascades.
func (s Service) DestroyOwnedByMachine(ctx context.Context, machineID string) error {
	if s.Store == nil {
		return unavailable("virtual media store is unavailable")
	}
	volumes, err := s.Store.ListMediaVolumesOwnedByMachine(ctx, machineID)
	if err != nil {
		return err
	}
	for _, mediaVolume := range volumes {
		if mediaVolume.OwnerDevice != nil {
			if _, err := s.Volumes.DestroyDeviceMedia(ctx, mediaVolume.OwnerTargetID, mediaVolume.ID); err != nil {
				return err
			}
			continue
		}
		binding := domain.PowerBinding{BMCMachineID: mediaVolume.OwnerBMCMachineID, TargetMachineID: mediaVolume.OwnerTargetID}
		if mediaVolume.AttachedMachineID != "" {
			if _, err := s.Eject(ctx, binding, mediaVolume.ID); err != nil {
				return err
			}
		}
		if _, err := s.Destroy(ctx, binding, mediaVolume.ID); err != nil {
			return err
		}
	}
	return nil
}

// ConfigurePowerBinding enforces pair ownership across retargeting: all media
// belonging to the old pair is removed before the relationship can change.
func (s Service) ConfigurePowerBinding(ctx context.Context, bmcMachineID, targetMachineID string, now time.Time) error {
	if s.Store == nil {
		return unavailable("virtual media store is unavailable")
	}
	bindings, err := s.Store.ListPowerBindings(ctx)
	if err != nil {
		return err
	}
	var currentTarget string
	for _, binding := range bindings {
		if binding.TargetMachineID == targetMachineID && targetMachineID != "" && binding.BMCMachineID != bmcMachineID {
			// Preserve the state provider's canonical conflict diagnostic without
			// deleting media owned by the caller's current relationship.
			return s.Store.ConfigurePowerBinding(ctx, bmcMachineID, targetMachineID, now)
		}
		if binding.BMCMachineID == bmcMachineID {
			currentTarget = binding.TargetMachineID
		}
	}
	if currentTarget == targetMachineID {
		return s.Store.ConfigurePowerBinding(ctx, bmcMachineID, targetMachineID, now)
	}
	if currentTarget != "" {
		if err := s.destroyPair(ctx, domain.PowerBinding{BMCMachineID: bmcMachineID, TargetMachineID: currentTarget}); err != nil {
			return err
		}
	}
	return s.Store.ConfigurePowerBinding(ctx, bmcMachineID, targetMachineID, now)
}

func (s Service) destroyPair(ctx context.Context, binding domain.PowerBinding) error {
	volumes, err := s.List(ctx, binding)
	if err != nil {
		return err
	}
	for _, mediaVolume := range volumes {
		if mediaVolume.AttachedMachineID != "" {
			if _, err := s.Eject(ctx, binding, mediaVolume.ID); err != nil {
				return err
			}
		}
		if _, err := s.Destroy(ctx, binding, mediaVolume.ID); err != nil {
			return err
		}
	}
	return nil
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func invalid(problem string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "virtual media request is invalid", Fields: []diagnostic.Field{{Label: "reason", Value: problem}}}
}

func unavailable(problem string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "virtual media operation is unavailable", Fields: []diagnostic.Field{{Label: "problem", Value: problem}}}
}
