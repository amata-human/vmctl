// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

var (
	ErrVolumeExists       = errors.New("volume name already exists")
	ErrVolumeInUse        = errors.New("volume is attached to a machine")
	ErrManagedMediaVolume = errors.New("volume is managed by the BMC virtual media API")
	ErrMediaRestarting    = errors.New("target machine restart is in progress")
)

const volumeColumns = `v.id, v.name,
CASE WHEN media.volume_id IS NULL THEN 'data' ELSE 'media' END,
v.path, v.size_bytes, v.phase, v.stack,
COALESCE(media.content_sha256, ''),
COALESCE(bmc_media.bmc_machine_id, ''), COALESCE(bmc.name, ''),
COALESCE(media.target_machine_id, ''), COALESCE(target.name, ''),
v.created_at, COALESCE(attached.id, ''), COALESCE(attached.name, ''),
COALESCE(device_media.device_id, ''), COALESCE(device_media.device_port, ''),
COALESCE(device_media.device_binding_id, ''), COALESCE(device_media.device_epoch, '')`

const volumeJoins = `
LEFT JOIN media_volumes media ON media.volume_id = v.id
LEFT JOIN bmc_media_volumes bmc_media ON bmc_media.volume_id = v.id
LEFT JOIN device_media_volumes device_media ON device_media.volume_id = v.id
LEFT JOIN machines bmc ON bmc.id = bmc_media.bmc_machine_id
LEFT JOIN machines target ON target.id = media.target_machine_id
LEFT JOIN machine_volume_attachments a ON a.volume_id = v.id
LEFT JOIN machines attached ON attached.id = a.machine_id`

func (s *Store) ListVolumes(ctx context.Context) ([]domain.Volume, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Volume, error) {
		return listVolumes(ctx, r)
	})
}

func listVolumes(ctx context.Context, r sqlRunner) ([]domain.Volume, error) {
	return queryVolumes(ctx, r, `SELECT `+volumeColumns+`
FROM volumes v
`+volumeJoins+`
ORDER BY v.created_at, v.id`)
}

func queryVolumes(ctx context.Context, r sqlRunner, query string, args ...any) ([]domain.Volume, error) {
	rows, err := r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query volumes: %w", err)
	}
	var volumes []domain.Volume
	for rows.Next() {
		volume, scanErr := scanVolume(rows)
		if scanErr != nil {
			return nil, closeRows(scanErr, rows)
		}
		volumes = append(volumes, volume)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close volume rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read volumes: %w", err)
	}
	return volumes, nil
}

func scanVolume(row scanner) (domain.Volume, error) {
	var volume domain.Volume
	var volumeType, phase, createdAt string
	var owner domain.DeviceMediaOwner
	if err := row.Scan(&volume.ID, &volume.Name, &volumeType, &volume.Path, &volume.SizeBytes, &phase,
		&volume.Stack, &volume.ContentSHA256,
		&volume.OwnerBMCMachineID, &volume.OwnerBMCMachineName,
		&volume.OwnerTargetID, &volume.OwnerTargetName,
		&createdAt, &volume.AttachedMachineID, &volume.AttachedMachineName,
		&owner.DeviceID, &owner.Port, &owner.BindingID, &owner.Epoch); err != nil {
		return volume, stateDecodeError(fmt.Errorf("decode volume row: %w", err))
	}
	volume.Type = domain.VolumeType(volumeType)
	if volume.Type != domain.VolumeTypeData && volume.Type != domain.VolumeTypeMedia {
		return volume, stateDecodeError(fmt.Errorf("decode volume %q type %q", volume.Name, volumeType))
	}
	volume.Phase = domain.VolumePhase(phase)
	if volume.Phase != domain.VolumeCreating && volume.Phase != domain.VolumeReady && volume.Phase != domain.VolumeDeleting {
		return volume, stateDecodeError(fmt.Errorf("decode volume %q phase %q", volume.Name, phase))
	}
	var err error
	volume.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return volume, stateDecodeError(fmt.Errorf("decode volume %q creation time: %w", volume.Name, err))
	}
	if owner.DeviceID != "" {
		volume.OwnerDevice = &owner
	}
	if err := volume.ValidateMediaOwnership(); err != nil {
		return volume, stateDecodeError(err)
	}
	return volume, nil
}

func (s *Store) ResolveVolume(ctx context.Context, target string) (domain.Volume, error) {
	volumes, err := s.ListVolumes(ctx)
	if err != nil {
		return domain.Volume{}, err
	}
	candidates := make([]identifier.Candidate, 0, len(volumes))
	for _, volume := range volumes {
		candidates = append(candidates, identifier.Candidate{ID: volume.ID, Name: volume.Name})
	}
	candidate, err := identifier.Resolve(target, candidates)
	if err != nil {
		return domain.Volume{}, resourceLookupError("volume", target, "ID", "volume list", err)
	}
	for _, volume := range volumes {
		if volume.ID == candidate.ID {
			return volume, nil
		}
	}
	return domain.Volume{}, resourceLookupError("volume", target, "ID", "volume list", identifier.ErrNotFound)
}

func (s *Store) AddVolume(ctx context.Context, volume domain.Volume) error {
	if volume.Type == "" {
		volume.Type = domain.VolumeTypeData
	}
	if volume.Type != domain.VolumeTypeData && volume.Type != domain.VolumeTypeMedia {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "volume type is invalid", Fields: []diagnostic.Field{{Label: "received type", Value: string(volume.Type)}}}
	}
	if err := volume.ValidateMediaOwnership(); err != nil {
		return err
	}
	return s.write(ctx, "register volume creation intent", func(conn *sql.Conn) error {
		if err := rejectStackTeardown(ctx, conn, volume.Stack); err != nil {
			return err
		}
		if volume.OwnerDevice != nil {
			if err := validateDeviceMediaOwner(ctx, conn, volume); err != nil {
				return err
			}
		}
		volumes, err := listVolumes(ctx, conn)
		if err != nil {
			return err
		}
		for _, existing := range volumes {
			if existing.ID == volume.ID {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "volume identity is already in use", Fields: []diagnostic.Field{{Label: "volume", Value: volume.ID}}, Cause: ErrVolumeExists}
			}
			if volume.OwnerDevice != nil && existing.OwnerDevice != nil && existing.OwnerTargetID == volume.OwnerTargetID {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "target already owns device boot media", Fields: []diagnostic.Field{{Label: "target machine", Value: volume.OwnerTargetID}, {Label: "volume", Value: existing.ID}}}
			}
			if existing.Name == volume.Name {
				return &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "volume name is already in use",
					Fields: []diagnostic.Field{{Label: "requested name", Value: volume.Name}, {Label: "existing volume", Value: fmt.Sprintf("%s (%s)", existing.Name, shortReference(existing.ID))}},
					Hint:   "choose a different volume name", Cause: ErrVolumeExists,
				}
			}
		}
		if err := validateMediaQuota(s.Dir(), volume, volumes); err != nil {
			return err
		}

		_, err = conn.ExecContext(ctx, `INSERT INTO volumes
(id, name, path, size_bytes, phase, stack, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			volume.ID, volume.Name, volume.Path, volume.SizeBytes, string(volume.Phase), volume.Stack, formatTime(volume.CreatedAt))
		if err != nil {
			return fmt.Errorf("add volume %q: %w", volume.Name, err)
		}
		if volume.Type == domain.VolumeTypeMedia {
			// The subtype is inserted first. Its composite FK is deferred
			// until this transaction also publishes the common media row.
			if owner := volume.OwnerDevice; owner != nil {
				if _, err := conn.ExecContext(ctx, `INSERT INTO device_media_volumes
(volume_id, target_machine_id, device_id, device_port, device_binding_id, device_epoch)
VALUES (?, ?, ?, ?, ?, ?)`, volume.ID, volume.OwnerTargetID,
					owner.DeviceID, owner.Port, owner.BindingID, owner.Epoch); err != nil {
					return fmt.Errorf("add device media ownership for volume %q: %w", volume.Name, err)
				}
			} else {
				if _, err := conn.ExecContext(ctx, `INSERT INTO bmc_media_volumes
(volume_id, target_machine_id, bmc_machine_id) VALUES (?, ?, ?)`,
					volume.ID, volume.OwnerTargetID, volume.OwnerBMCMachineID); err != nil {
					return fmt.Errorf("add BMC media ownership for volume %q: %w", volume.Name, err)
				}
			}
			if _, err := conn.ExecContext(ctx, `INSERT INTO media_volumes
(volume_id, content_sha256, target_machine_id) VALUES (?, ?, ?)`,
				volume.ID, volume.ContentSHA256, volume.OwnerTargetID); err != nil {
				return fmt.Errorf("add shared media identity for volume %q: %w", volume.Name, err)
			}
		}
		return nil
	})
}

func (s *Store) CompareAndSwapVolumePhase(ctx context.Context, id string, expected, desired domain.VolumePhase) (domain.Volume, error) {
	var result domain.Volume
	err := s.write(ctx, "update volume state", func(conn *sql.Conn) error {
		updated, err := conn.ExecContext(ctx, `UPDATE volumes SET phase = ? WHERE id = ? AND phase = ?`, desired, id, expected)
		if err != nil {
			return fmt.Errorf("update volume phase: %w", err)
		}
		rows, err := updated.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect volume phase update: %w", err)
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		volumes, err := listVolumes(ctx, conn)
		if err != nil {
			return err
		}
		for _, volume := range volumes {
			if volume.ID == id {
				if desired == domain.VolumeReady && volume.OwnerDevice != nil {
					if err := validateDeviceMediaOwner(ctx, conn, volume); err != nil {
						return err
					}
				}
				result = volume
				return nil
			}
		}
		return identifier.ErrNotFound
	})
	return result, err
}

// BeginVolumeRemoval atomically proves that no machine references the volume
// and records deletion intent before filesystem mutation starts.
func (s *Store) BeginVolumeRemoval(ctx context.Context, target string) (domain.Volume, error) {
	var selected domain.Volume
	err := s.write(ctx, "register volume deletion intent", func(conn *sql.Conn) error {
		volumes, err := listVolumes(ctx, conn)
		if err != nil {
			return err
		}
		candidates := make([]identifier.Candidate, 0, len(volumes))
		for _, volume := range volumes {
			candidates = append(candidates, identifier.Candidate{ID: volume.ID, Name: volume.Name})
		}
		candidate, err := identifier.Resolve(target, candidates)
		if err != nil {
			return resourceLookupError("volume", target, "ID", "volume list", err)
		}
		for _, volume := range volumes {
			if volume.ID != candidate.ID {
				continue
			}
			if volume.Type == domain.VolumeTypeMedia {
				hint := "use the BMC virtual media Destroy operation"
				if volume.OwnerDevice != nil {
					hint = "replace the device boot image or destroy its target machine"
				}
				return &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "virtual media cannot be removed as a data volume",
					Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}},
					Hint:   hint, Cause: ErrManagedMediaVolume,
				}
			}
			if volume.AttachedMachineID != "" {
				return &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "volume cannot be deleted while attached to a machine",
					Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}, {Label: "attached machine", Value: volume.AttachedMachineName}},
					Hint:   "destroy the attached machine before deleting the volume", Cause: ErrVolumeInUse,
				}
			}
			selected = volume
			if volume.Phase == domain.VolumeDeleting {
				return nil
			}
			if _, err := conn.ExecContext(ctx, `UPDATE volumes SET phase = ? WHERE id = ?`, domain.VolumeDeleting, volume.ID); err != nil {
				return fmt.Errorf("record volume deletion intent: %w", err)
			}
			selected.Phase = domain.VolumeDeleting
			return nil
		}
		return identifier.ErrNotFound
	})
	return selected, err
}

func (s *Store) RemoveDeletingVolume(ctx context.Context, id string) error {
	return s.write(ctx, "remove volume state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `DELETE FROM volumes WHERE id = ? AND phase = ?`, id, domain.VolumeDeleting)
		if err != nil {
			return fmt.Errorf("remove volume state: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect volume state removal: %w", err)
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}

func (s *Store) ListMediaVolumes(ctx context.Context, bmcMachineID, targetMachineID string) ([]domain.Volume, error) {
	volumes, err := s.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]domain.Volume, 0)
	for _, volume := range volumes {
		if volume.Type == domain.VolumeTypeMedia && volume.OwnerDevice == nil && volume.OwnerBMCMachineID == bmcMachineID && volume.OwnerTargetID == targetMachineID {
			result = append(result, volume)
		}
	}
	return result, nil
}

func (s *Store) ListMediaVolumesOwnedByMachine(ctx context.Context, machineID string) ([]domain.Volume, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Volume, error) {
		return queryVolumes(ctx, r, `SELECT `+volumeColumns+` FROM volumes v `+volumeJoins+`
WHERE media.target_machine_id = ? OR bmc_media.bmc_machine_id = ? ORDER BY v.created_at, v.id`, machineID, machineID)
	})
}

func (s *Store) InsertMediaVolume(ctx context.Context, bmcMachineID, targetMachineID, volumeID string) (domain.Volume, error) {
	var selected domain.Volume
	err := s.write(ctx, "insert BMC virtual media", func(conn *sql.Conn) error {
		volume, err := exactOwnedMediaVolume(ctx, conn, bmcMachineID, targetMachineID, volumeID)
		if err != nil {
			return err
		}
		if volume.Phase != domain.VolumeReady {
			return mediaPhaseError(volume)
		}
		if err := rejectMediaChangeDuringRestart(ctx, conn, targetMachineID); err != nil {
			return err
		}
		if volume.AttachedMachineID != "" {
			if volume.AttachedMachineID != targetMachineID {
				return fmt.Errorf("virtual media %q is attached to an unexpected machine", volume.Name)
			}
			selected = volume
			return nil
		}
		var ordinal int
		if err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(ordinal) + 1, 0)
FROM machine_volume_attachments WHERE machine_id = ?`, targetMachineID).Scan(&ordinal); err != nil {
			return fmt.Errorf("choose virtual media attachment position: %w", err)
		}
		slot, err := freeMediaSlot(ctx, conn, targetMachineID)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO machine_volume_attachments
(machine_id, volume_id, ordinal, read_only, media_slot) VALUES (?, ?, ?, 1, ?)`, targetMachineID, volumeID, ordinal, slot); err != nil {
			return fmt.Errorf("insert virtual media %q: %w", volume.Name, err)
		}
		selected = volume
		selected.AttachedMachineID = targetMachineID
		selected.AttachedMachineName = volume.OwnerTargetName
		return nil
	})
	return selected, err
}

// freeMediaSlot returns the lowest media slot no inserted medium of the target
// holds. Ejecting a medium frees its slot, so replacing one drive's medium
// reuses that slot and leaves the other medium's slot, and serial, unchanged.
func freeMediaSlot(ctx context.Context, conn *sql.Conn, targetMachineID string) (_ int, returnErr error) {
	rows, err := conn.QueryContext(ctx, `SELECT media_slot FROM machine_volume_attachments
WHERE machine_id = ? AND media_slot IS NOT NULL`, targetMachineID)
	if err != nil {
		return 0, fmt.Errorf("inspect virtual media slots: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close virtual media slot query: %w", closeErr))
		}
	}()
	taken := map[int]bool{}
	for rows.Next() {
		var slot int
		if err := rows.Scan(&slot); err != nil {
			return 0, fmt.Errorf("read virtual media slot: %w", err)
		}
		taken[slot] = true
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("inspect virtual media slots: %w", err)
	}
	slot := 0
	for taken[slot] {
		slot++
	}
	return slot, nil
}

// EjectMediaVolume removes desired attachment intent. An already-ejected
// owned volume is returned successfully.
func (s *Store) EjectMediaVolume(ctx context.Context, bmcMachineID, targetMachineID, volumeID string) (domain.Volume, error) {
	var selected domain.Volume
	err := s.write(ctx, "eject BMC virtual media", func(conn *sql.Conn) error {
		volume, err := exactOwnedMediaVolume(ctx, conn, bmcMachineID, targetMachineID, volumeID)
		if err != nil {
			return err
		}
		if err := rejectMediaChangeDuringRestart(ctx, conn, targetMachineID); err != nil {
			return err
		}
		if volume.AttachedMachineID != "" && volume.AttachedMachineID != targetMachineID {
			return fmt.Errorf("virtual media %q is attached to an unexpected machine", volume.Name)
		}
		result, err := conn.ExecContext(ctx, `DELETE FROM machine_volume_attachments
WHERE machine_id = ? AND volume_id = ?`, targetMachineID, volumeID)
		if err != nil {
			return fmt.Errorf("eject virtual media %q: %w", volume.Name, err)
		}
		if _, err := result.RowsAffected(); err != nil {
			return fmt.Errorf("inspect virtual media eject: %w", err)
		}
		volume.AttachedMachineID = ""
		volume.AttachedMachineName = ""
		selected = volume
		return nil
	})
	return selected, err
}

func (s *Store) BeginMediaVolumeRemoval(ctx context.Context, bmcMachineID, targetMachineID, volumeID string) (domain.Volume, error) {
	var selected domain.Volume
	err := s.write(ctx, "register virtual media deletion intent", func(conn *sql.Conn) error {
		volume, err := exactOwnedMediaVolume(ctx, conn, bmcMachineID, targetMachineID, volumeID)
		if err != nil {
			return err
		}
		if volume.AttachedMachineID != "" {
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "virtual media cannot be destroyed while inserted",
				Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}},
				Hint:   "eject the media before destroying it", Cause: ErrVolumeInUse,
			}
		}
		selected = volume
		if volume.Phase == domain.VolumeDeleting {
			return nil
		}
		if _, err := conn.ExecContext(ctx, `UPDATE volumes SET phase = ? WHERE id = ?`, domain.VolumeDeleting, volume.ID); err != nil {
			return fmt.Errorf("record virtual media deletion intent: %w", err)
		}
		selected.Phase = domain.VolumeDeleting
		return nil
	})
	return selected, err
}

// AbortMediaVolumeCreation removes only an unready media record. It exists so
// a rejected or interrupted upload cannot leave ownership that blocks a later
// relationship change.
func (s *Store) AbortMediaVolumeCreation(ctx context.Context, id string) error {
	return s.write(ctx, "abort virtual media creation intent", func(conn *sql.Conn) error {
		volumes, err := listVolumes(ctx, conn)
		if err != nil {
			return err
		}
		var eligible bool
		for _, v := range volumes {
			if v.ID == id && v.Type == domain.VolumeTypeMedia && v.Phase == domain.VolumeCreating {
				eligible = true
			}
		}
		if !eligible {
			return identifier.ErrNotFound
		}
		result, err := conn.ExecContext(ctx, `DELETE FROM volumes WHERE id = ? AND phase = ?`, id, domain.VolumeCreating)
		if err != nil {
			return fmt.Errorf("abort virtual media creation: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect aborted virtual media creation: %w", err)
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}

func exactOwnedMediaVolume(ctx context.Context, r sqlRunner, bmcMachineID, targetMachineID, volumeID string) (domain.Volume, error) {
	volumes, err := listVolumes(ctx, r)
	if err != nil {
		return domain.Volume{}, err
	}
	for _, volume := range volumes {
		if volume.ID == volumeID && volume.Type == domain.VolumeTypeMedia && volume.OwnerDevice == nil &&
			volume.OwnerBMCMachineID == bmcMachineID && volume.OwnerTargetID == targetMachineID {
			return volume, nil
		}
	}
	return domain.Volume{}, resourceLookupError("virtual media", volumeID, "ID", "virtual media list", identifier.ErrNotFound)
}

func rejectMediaChangeDuringRestart(ctx context.Context, r sqlRunner, targetMachineID string) error {
	var restarting int
	if err := r.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM machine_boot_intents WHERE machine_id = ?)`, targetMachineID).Scan(&restarting); err != nil {
		return fmt.Errorf("inspect target machine restart intent: %w", err)
	}
	if restarting != 0 {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "virtual media cannot change during a target restart",
			Hint: "wait for the target restart to finish, then retry", Cause: ErrMediaRestarting,
		}
	}
	return nil
}

func mediaPhaseError(volume domain.Volume) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "virtual media is not ready",
		Fields: []diagnostic.Field{{Label: "volume", Value: volume.Name}, {Label: "saved state", Value: string(volume.Phase)}},
		Hint:   "finish or destroy the media upload before inserting it",
	}
}
