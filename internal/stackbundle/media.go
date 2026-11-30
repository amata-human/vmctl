// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stackbundle

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

const mediaVersion = 5

// Media retains immutable BMC media independently of a VM's writable root disk.
// The catalog identity, ownership and attachment slot survive path relocation.
type Media struct {
	Spec domain.Volume `json:"spec"`
	File File          `json:"file"`
}

func validateMediaAttachment(a domain.VolumeAttachment) error {
	if a.Type != domain.VolumeTypeMedia || !a.ReadOnly || a.OwnerBMCID == "" || a.OwnerDevice != nil || a.MediaSlot < 0 || a.Controller != "" {
		return failure("checkpoint requires read-only BMC virtual media", fmt.Errorf("volume %s", a.VolumeID))
	}
	return nil
}
func (b Bundle) validateMedia(check func(File) error) error {
	if len(b.Media) > 0 && b.Version < mediaVersion {
		return failure("bundle virtual media requires format 5 or later", nil)
	}
	machines := map[string]bool{}
	for _, m := range b.Machines {
		machines[m.Spec.ID] = true
	}
	seenNames := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(b.Media)) {
		media := b.Media[id]
		v := media.Spec
		if !validName(id) || id != v.ID || !validName(v.Name) || seenNames[v.Name] || v.Type != domain.VolumeTypeMedia || v.Phase != domain.VolumeReady || v.OwnerDevice != nil || !machines[v.OwnerBMCMachineID] || !machines[v.OwnerTargetID] || v.OwnerBMCMachineID == v.OwnerTargetID || (v.Stack != "" && v.Stack != b.Stack.Name) || (v.AttachedMachineID != "" && v.AttachedMachineID != v.OwnerTargetID) {
			return failure("bundle virtual media identity or ownership is invalid", fmt.Errorf("volume %s", id))
		}
		if err := v.ValidateMediaOwnership(); err != nil {
			return failure("bundle virtual media ownership is invalid", err)
		}
		if media.File.Path != filepath.Join(b.Stack.Name, ".media", id, "disk.raw") || media.File.Size != v.SizeBytes || media.File.SHA256 != v.ContentSHA256 {
			return failure("bundle virtual media content identity is invalid", fmt.Errorf("volume %s", id))
		}
		if err := check(media.File); err != nil {
			return failure("bundle virtual media cannot be verified", err)
		}
		seenNames[v.Name] = true
	}
	attached := map[string]bool{}
	for _, m := range b.Machines {
		slots := map[int]bool{}
		for _, a := range m.Spec.Volumes {
			if err := validateMediaAttachment(a); err != nil {
				return err
			}
			media, ok := b.Media[a.VolumeID]
			expected := media.Spec.BootAttachment()
			expected.MediaSlot = a.MediaSlot
			if !ok || !reflect.DeepEqual(expected, a) || media.Spec.OwnerTargetID != m.Spec.ID || media.Spec.AttachedMachineID != m.Spec.ID || attached[a.VolumeID] || slots[a.MediaSlot] {
				return failure("bundle virtual media attachment is invalid", fmt.Errorf("machine %s, volume %s, slot %d", m.Spec.Name, a.VolumeID, a.MediaSlot))
			}
			slots[a.MediaSlot] = true
			attached[a.VolumeID] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(b.Media)) {
		media := b.Media[id]
		if (media.Spec.AttachedMachineID != "") != attached[id] {
			return failure("bundle virtual media attachment is missing", fmt.Errorf("volume %s", id))
		}
	}
	return nil
}

// mediaInventory includes ejected media and either captured ownership endpoint.
// Preparation and locked validation must use the same membership rule.
func (s Service) mediaInventory(ctx context.Context, b Bundle) (map[string]domain.Volume, error) {
	all, err := s.Store.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	machines := map[string]bool{}
	for _, m := range b.Machines {
		machines[m.Spec.ID] = true
	}
	inventory := map[string]domain.Volume{}
	for _, v := range all {
		if v.Type == domain.VolumeTypeMedia && (machines[v.OwnerTargetID] || machines[v.OwnerBMCMachineID]) {
			inventory[v.ID] = v
		}
	}
	return inventory, nil
}

func (s Service) collectMedia(ctx context.Context, b *Bundle) error {
	inventory, err := s.mediaInventory(ctx, *b)
	if err != nil {
		return err
	}
	b.Media = map[string]Media{}
	for _, id := range slices.Sorted(maps.Keys(inventory)) {
		v := inventory[id]
		if v.Path != filepath.Join(s.Store.Dir(), "volumes", v.ID, "disk.raw") {
			return failure("checkpoint virtual media storage path is invalid", fmt.Errorf("volume %s", v.ID))
		}
		rel := filepath.Join("volumes", v.ID, "disk.raw")
		file, err := describeFile(ctx, s.Store.Dir(), rel)
		if err != nil {
			return failure("checkpoint virtual media cannot be read", err)
		}
		file.Path = filepath.Join(b.Stack.Name, ".media", v.ID, "disk.raw")
		b.Media[v.ID] = Media{Spec: v, File: file}
	}
	if len(b.Media) > 0 && b.Version < mediaVersion {
		b.Version = mediaVersion
	}
	if err := b.validateMedia(func(File) error { return nil }); err != nil {
		return err
	}
	bindings, err := s.Store.ListPowerBindings(ctx)
	if err != nil {
		return err
	}
	return b.validateMediaBindings(bindings)
}
func (s Service) captureMedia(ctx context.Context, b Bundle, staging string) error {
	for _, id := range slices.Sorted(maps.Keys(b.Media)) {
		media := b.Media[id]
		path := filepath.Join(staging, media.File.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := copyFile(ctx, media.Spec.Path, path); err != nil {
			return failure("virtual media cannot be captured", err)
		}
		actual, err := describeFile(ctx, staging, media.File.Path)
		if err != nil {
			return err
		}
		if actual != media.File {
			return failure("virtual media changed during capture", fmt.Errorf("volume %s", media.Spec.ID))
		}
		if err := syncDir(filepath.Dir(path)); err != nil {
			return err
		}
	}
	if len(b.Media) > 0 {
		return syncDir(filepath.Join(staging, b.Stack.Name, ".media"))
	}
	return nil
}
func (s Service) checkMediaConflicts(ctx context.Context, b Bundle) error {
	for _, id := range slices.Sorted(maps.Keys(b.Media)) {
		media := b.Media[id]
		for _, target := range []string{id, media.Spec.Name} {
			if _, err := s.Store.ResolveVolume(ctx, target); !errors.Is(err, identifier.ErrNotFound) {
				return failure("restore virtual media identity is already in use", err)
			}
		}
		if _, err := os.Lstat(filepath.Join(s.Store.Dir(), "volumes", id)); !errors.Is(err, os.ErrNotExist) {
			return failure("restore virtual media storage already exists", err)
		}
	}
	return nil
}
func (s Service) restoreMedia(ctx context.Context, b Bundle, root *os.Root) (resultErr error) {
	for _, id := range slices.Sorted(maps.Keys(b.Media)) {
		media := b.Media[id]
		v := media.Spec
		dir := filepath.Join(s.Store.Dir(), "volumes", id)
		if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		registered := false
		defer func() {
			if !registered {
				resultErr = errors.Join(resultErr, os.RemoveAll(dir))
			}
		}()
		v.Path = filepath.Join(dir, "disk.raw")
		v.AttachedMachineID = ""
		v.AttachedMachineName = ""
		if err := copyChunk(ctx, root, media.File, v.Path); err != nil {
			return err
		}
		if err := syncDir(dir); err != nil {
			return err
		}
		if err := s.Store.AddVolume(ctx, v); err != nil {
			return err
		}
		registered = true
	}
	for _, chunk := range b.Machines {
		if len(chunk.Spec.Volumes) == 0 {
			continue
		}
		if _, err := s.Store.Update(ctx, chunk.Spec.ID, func(m *domain.Machine) error {
			m.Volumes = append([]domain.VolumeAttachment(nil), chunk.Spec.Volumes...)
			for i := range m.Volumes {
				m.Volumes[i].Path = filepath.Join(s.Store.Dir(), "volumes", m.Volumes[i].VolumeID, "disk.raw")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func machineWithoutMedia(m domain.Machine) domain.Machine { m.Volumes = nil; return m }

func (b Bundle) validateMediaBindings(bindings []domain.PowerBinding) error {
	bound := map[string]string{}
	for _, binding := range bindings {
		bound[binding.TargetMachineID] = binding.BMCMachineID
	}
	for _, id := range slices.Sorted(maps.Keys(b.Media)) {
		media := b.Media[id]
		if bound[media.Spec.OwnerTargetID] != media.Spec.OwnerBMCMachineID {
			return failure("checkpoint virtual media power binding is invalid", fmt.Errorf("volume %s", id))
		}
	}
	return nil
}

// Desired media can change while a guest runs. A capture must use the block
// devices from the current launch, rather than next-boot attachment intent.
func validateRuntimeMedia(m domain.Machine) error {
	known := m.Runtime != nil && m.Runtime.VolumeAttachments != nil
	if known {
		launched := m.Runtime.VolumeAttachments.Volumes
		if len(launched) != len(m.Volumes) || !slices.EqualFunc(launched, m.Volumes, func(a, b domain.VolumeAttachment) bool { return reflect.DeepEqual(a, b) }) {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "checkpoint media differs from the running launch", Fields: []diagnostic.Field{{Label: "machine", Value: m.Name}}, Hint: "restart the machine to apply media changes before taking a checkpoint"}
		}
		return nil
	}
	hasMedia := len(m.Volumes) != 0
	if m.Runtime != nil && m.Runtime.Hardware != nil {
		for _, a := range m.Runtime.Hardware.Devices {
			hasMedia = hasMedia || strings.HasPrefix(a.ID, "volume:")
		}
	}
	if hasMedia {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "checkpoint media launch evidence is unavailable", Fields: []diagnostic.Field{{Label: "machine", Value: m.Name}}, Hint: "restart the machine to record its media attachments before taking a checkpoint"}
	}
	return nil
}
func (s Service) validateFrozenMedia(ctx context.Context, b Bundle, machines []domain.Machine) error {
	for _, m := range machines {
		if !reflect.DeepEqual(m.Volumes, b.Machines[m.Name].Spec.Volumes) {
			return failure("virtual media attachments changed before pause", fmt.Errorf("machine %s", m.Name))
		}
		if err := validateRuntimeMedia(m); err != nil {
			return err
		}
	}
	// WithFrozen holds the machine claims, preventing media mutations while
	// this complete catalog snapshot is compared and subsequently captured.
	current, err := s.mediaInventory(ctx, b)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for id := range b.Media {
		ids[id] = true
	}
	for id := range current {
		ids[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		expected, existed := b.Media[id]
		volume, exists := current[id]
		change := ""
		switch {
		case !existed:
			change = "added"
		case !exists:
			change = "removed"
		case !reflect.DeepEqual(volume, expected.Spec):
			change = "changed"
		}
		if change != "" {
			return &diagnostic.Error{
				Code:    diagnostic.CodeConflict,
				Summary: "virtual media inventory changed during checkpoint preparation",
				Fields:  []diagnostic.Field{{Label: "volume", Value: id}, {Label: "change", Value: change}},
				Hint:    "retry the checkpoint to capture the current media inventory",
			}
		}
	}
	return nil
}
