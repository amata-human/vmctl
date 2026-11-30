// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"context"
	"errors"
	"io"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/media"
)

// BootDeviceMedia uploads and boots one opaque image on the already powered-off
// chip. The owner is resolved by vmd, never supplied by native device code.
func (s MachineService) BootDeviceMedia(ctx context.Context, target string, authorize func(context.Context) error, owner domain.Volume, source io.Reader) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Machine, error) {
		if authorize == nil {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device boot authorization is unavailable"}
		}
		if err := authorize(ctx); err != nil {
			return domain.Machine{}, err
		}
		if owner.OwnerTargetID != id || owner.OwnerDevice == nil || owner.OwnerBMCMachineID != "" {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device boot target changed"}
		}
		machine, err := s.store.Resolve(ctx, id)
		if err != nil {
			return domain.Machine{}, err
		}
		if machine.State != domain.MachineStopped || machine.Runtime != nil || machine.BootIntent != nil {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device boot requires a powered-off chip without an accepted boot"}
		}
		pending, ok := s.store.(interface {
			ActivePowerOperation(context.Context, string) (domain.PowerOperation, error)
		})
		if !ok {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device boot management operation checks are unavailable"}
		}
		if _, err := pending.ActivePowerOperation(ctx, id); err == nil {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device boot conflicts with an active management operation"}
		} else if !errors.Is(err, identifier.ErrNotFound) {
			return domain.Machine{}, err
		}
		store, ok := s.store.(media.Store)
		if !ok {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device boot storage is unavailable"}
		}
		service := media.NewService(store)
		if err := service.ReplaceDeviceMedia(ctx, id); err != nil {
			return domain.Machine{}, err
		}
		volume, err := service.Import(ctx, owner, source)
		if err != nil {
			return domain.Machine{}, err
		}
		selection := volume.BootSelection()
		// Revalidate after the bounded transfer and before publishing boot intent.
		if err := authorize(ctx); err != nil {
			return domain.Machine{}, err
		}
		if _, err := s.store.Update(ctx, id, func(m *domain.Machine) error {
			if m.State != domain.MachineStopped || m.Runtime != nil || m.BootIntent != nil {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device boot target changed during upload"}
			}
			m.BootSetting = &domain.BootSetting{ID: selection.MediaID, Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: &selection}}
			return nil
		}); err != nil {
			return domain.Machine{}, err
		}
		return s.start(ctx, id)
	})
}
func (s transitionService) validateMediaBoot(ctx context.Context, m domain.Machine) error {
	if m.BootIntent == nil || m.BootIntent.Option.Media == nil {
		return nil
	}
	store, ok := s.Store.(media.Store)
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "media boot storage is unavailable"}
	}
	return media.NewService(store).ValidateBoot(ctx, m.ID, *m.BootIntent.Option.Media)
}
