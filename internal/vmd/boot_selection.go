// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"strings"

	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

const bootSelectionProtocolVersion = 1

// bootSelectionStatus reports intent, never firmware's currently running boot
// device. Only the media ID is exposed to the BMC, not host paths or owner IDs.
type bootSelectionStatus struct {
	Device  string `json:"boot_device"`
	MediaID string `json:"media_id,omitempty"`
}

type bootSelectionResponse struct {
	Pending  bootSelectionStatus  `json:"pending"`
	Reserved *bootSelectionStatus `json:"reserved,omitempty"`
}

type bootSelectionBroker interface {
	BootSelection(context.Context, uint32) (bootSelectionResponse, error)
	SetBootMedia(context.Context, uint32, string) (bootSelectionResponse, error)
}

func machineBootSelection(machine domain.Machine) bootSelectionResponse {
	result := bootSelectionResponse{Pending: bootSelectionStatus{Device: "disk"}}
	if machine.BootSetting != nil {
		result.Pending = optionStatus(machine.BootSetting.Option)
	}
	if machine.BootIntent != nil {
		reserved := optionStatus(machine.BootIntent.Option)
		result.Reserved = &reserved
	}
	return result
}
func optionStatus(option domain.BootOption) bootSelectionStatus {
	result := bootSelectionStatus{Device: option.Source}
	if option.Media != nil {
		result.MediaID = option.Media.MediaID
	}
	return result
}

// oneTimeBootOption is a peer-scoped selection. Media ownership and content
// identity are resolved by the daemon, never accepted from the caller.
type oneTimeBootOption struct {
	Source  string `json:"source"`
	MediaID string `json:"media_id,omitempty"`
}

type oneTimeBootBroker interface {
	SetOneTimeBootOption(context.Context, uint32, oneTimeBootOption) (bootSelectionResponse, error)
}

func (b *PowerBroker) SetOneTimeBootOption(ctx context.Context, peerCID uint32, option oneTimeBootOption) (bootSelectionResponse, error) {
	if option.Source == domain.BootMedia {
		return b.SetBootMedia(ctx, peerCID, option.MediaID)
	}
	if (option.Source != domain.BootDisk && option.Source != domain.BootNetwork) || option.MediaID != "" {
		return bootSelectionResponse{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "one-time boot option is invalid", Hint: "select disk, network, or media with an inserted media ID"}
	}
	return b.withBootSelection(ctx, peerCID, func(ctx context.Context, store *state.Store, binding domain.PowerBinding, target domain.Machine) (bootSelectionResponse, error) {
		id, err := identifier.NewCompact()
		if err != nil {
			return bootSelectionResponse{}, err
		}
		saved, err := store.Update(ctx, target.ID, func(current *domain.Machine) error {
			current.BootSetting = &domain.BootSetting{ID: id, Lifetime: domain.BootOnce, Option: domain.BootOption{Source: option.Source}}
			return nil
		})
		return machineBootSelection(saved), err
	})
}

func (b *PowerBroker) BootSelection(ctx context.Context, peerCID uint32) (bootSelectionResponse, error) {
	return b.withBootSelection(ctx, peerCID, func(_ context.Context, _ *state.Store, _ domain.PowerBinding, target domain.Machine) (bootSelectionResponse, error) {
		return machineBootSelection(target), nil
	})
}

func (b *PowerBroker) SetBootMedia(ctx context.Context, peerCID uint32, mediaID string) (bootSelectionResponse, error) {
	if strings.TrimSpace(mediaID) == "" {
		return bootSelectionResponse{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC media boot request requires a media ID"}
	}
	return b.withBootSelection(ctx, peerCID, func(ctx context.Context, store *state.Store, binding domain.PowerBinding, target domain.Machine) (bootSelectionResponse, error) {
		// Resolve the exact ID through this pair's catalog. Names, prefixes,
		// guest slot serials, and host paths are intentionally not accepted.
		volumes, err := store.ListMediaVolumes(ctx, binding.BMCMachineID, binding.TargetMachineID)
		if err != nil {
			return bootSelectionResponse{}, err
		}
		var selected *domain.MediaBootSelection
		for _, volume := range volumes {
			if volume.ID == mediaID && volume.Phase == domain.VolumeReady && volume.AttachedMachineID == target.ID {
				selection := volume.BootSelection()
				selected = &selection
				break
			}
		}
		if selected == nil {
			return bootSelectionResponse{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput,
				Summary: "BMC boot media is not inserted for this target",
				Hint:    "list and insert an owned media ID before selecting it for boot"}
		}
		if err := bootselection.ValidateMedia(target, *selected); err != nil {
			return bootSelectionResponse{}, err
		}
		id, err := identifier.NewCompact()
		if err != nil {
			return bootSelectionResponse{}, err
		}
		saved, err := store.Update(ctx, target.ID, func(current *domain.Machine) error {
			if err := bootselection.ValidateMedia(*current, *selected); err != nil {
				return err
			}
			current.BootSetting = &domain.BootSetting{ID: id, Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: selected}}
			return nil
		})
		if err != nil {
			return bootSelectionResponse{}, err
		}
		return machineBootSelection(saved), nil
	})
}

func (b *PowerBroker) withBootSelection(ctx context.Context, peerCID uint32, operation func(context.Context, *state.Store, domain.PowerBinding, domain.Machine) (bootSelectionResponse, error)) (result bootSelectionResponse, returnErr error) {
	resolved, err := b.resolveBinding(ctx, peerCID)
	if err != nil {
		return result, err
	}
	operationCtx, cancel := context.WithTimeout(ctx, resolved.Config.PowerRequestTimeout)
	defer cancel()
	defer func() {
		returnErr = powerOperationTimeout(ctx, operationCtx, resolved.Config.PowerRequestTimeout, returnErr)
	}()
	// Selection updates serialize in the store transaction, independently of
	// the machine claim held by a potentially long-running accepted boot.
	store, releaseStore, err := openPowerStore(b.OpenStore, resolved.Directory, resolved.Config)
	if err != nil {
		return result, err
	}
	defer func() {
		if err := releaseStore(); err != nil {
			returnErr = retainCleanup(returnErr, err)
		}
	}()
	target, err := store.Resolve(operationCtx, resolved.Binding.TargetMachineID)
	if err != nil {
		return result, err
	}
	return operation(operationCtx, store, resolved.Binding, target)
}
