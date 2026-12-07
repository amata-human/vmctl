// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/macaddr"
)

// MachineReconcileKeys enumerates the periodic inventory. Outstanding durable
// revisions are offered first, including on the first sweep after restart.
func (s *Store) MachineReconcileKeys(ctx context.Context) ([]string, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]string, error) {
		rows, err := r.QueryContext(ctx, "SELECT id FROM machines ORDER BY (desired_revision > reconciled_revision) DESC, id")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return ids, rows.Err()
	})
}

func (s *Store) MachineDesiredRevision(ctx context.Context, id string) (int64, error) {
	return readStore(ctx, s, func(r sqlRunner) (int64, error) {
		var revision int64
		err := r.QueryRowContext(ctx, "SELECT desired_revision FROM machines WHERE id=?", id).Scan(&revision)
		return revision, err
	})
}

// RecordMachineReconciled stamps a completed observation while its machine claim is held.
func (s *Store) RecordMachineReconciled(ctx context.Context, id string, revision int64) error {
	return s.writeWithEvents(ctx, machineEvents{id: id}, "record machine reconciliation", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, "UPDATE machines SET last_observed_state=state, last_reconciled_at=?, reconciled_revision=? WHERE id=? AND desired_revision=? AND force_stop_id IS NULL AND NOT EXISTS (SELECT 1 FROM machine_boot_intents WHERE machine_id=machines.id)", formatTime(time.Now().UTC()), revision, id, revision)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 1 {
			return err
		}
		var current int64
		var pending bool
		err = conn.QueryRowContext(ctx, `SELECT desired_revision, force_stop_id IS NOT NULL OR EXISTS
			(SELECT 1 FROM machine_boot_intents WHERE machine_id=machines.id) FROM machines WHERE id=?`, id).Scan(&current, &pending)
		if err == sql.ErrNoRows {
			return identifier.ErrNotFound
		}
		if err != nil {
			return err
		}
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine observation was superseded before completion",
			Fields: []diagnostic.Field{{Label: "machine", Value: id}, {Label: "observed revision", Value: strconv.FormatInt(revision, 10)},
				{Label: "desired revision", Value: strconv.FormatInt(current, 10)}, {Label: "pending power intent", Value: strconv.FormatBool(pending)}}}
	})
}

func (s *Store) List(ctx context.Context) ([]domain.Machine, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Machine, error) { return listMachines(ctx, r) })
}

func (s *Store) Add(ctx context.Context, machine domain.Machine) error {
	_, err := s.RegisterMachine(ctx, machine)
	return err
}

// RegisterMachine selects an available name and inserts the machine in the
// same write transaction, so concurrent creates cannot claim the same name.
func (s *Store) RegisterMachine(ctx context.Context, machine domain.Machine) (domain.Machine, error) {
	if err := machine.ValidateDiskAttachments(); err != nil {
		return domain.Machine{}, err
	}
	if machine.DesiredState == "" {
		machine.DesiredState = machine.State
	}
	domain.NormalizeMachineNICs(&machine)
	err := s.write(ctx, "add machine state", func(conn *sql.Conn) error {
		if machine.Image != "" && machine.BackingImageID == "" {
			images, err := listImages(ctx, conn)
			if err != nil {
				return err
			}
			for _, image := range images {
				if image.Tag == machine.Image && image.Current {
					machine.BackingImageID = image.ID
					machine.BackingImageHash = image.Hash
					break
				}
			}
		}
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		assignMachineName(&machine, machines)
		if err := checkMachineConflicts(machine, machines, ""); err != nil {
			return err
		}
		if err := validateMachineVolumeReferences(ctx, conn, machine); err != nil {
			return err
		}
		if err := insertMachine(ctx, conn, machine); err != nil {
			return fmt.Errorf("add machine %q: %w", machine.Name, err)
		}
		return nil
	})
	if err != nil {
		return domain.Machine{}, err
	}
	if machine.Runtime != nil {
		logMachineRuntimeTransition(ctx, "machine runtime state added", machine, runtimeLogState{}, runtimeLogStateOf(machine.Runtime))
	}
	return machine, nil
}

// ValidateMachineRegistration checks every catalog constraint that is knowable
// before machine storage is prepared. RegisterMachine repeats the check inside its
// write transaction so a concurrent registration cannot race this preflight.
func (s *Store) ValidateMachineRegistration(ctx context.Context, machine domain.Machine) error {
	if err := machine.ValidateDiskAttachments(); err != nil {
		return err
	}
	domain.NormalizeMachineNICs(&machine)
	machines, err := s.List(ctx)
	if err != nil {
		return err
	}
	assignMachineName(&machine, machines)
	if err := checkMachineConflicts(machine, machines, ""); err != nil {
		return err
	}
	volumes, err := s.ListVolumes(ctx)
	if err != nil {
		return err
	}
	return validateMachineVolumeReferencesFromList(machine, volumes)
}

func assignMachineName(machine *domain.Machine, existing []domain.Machine) {
	if machine.Name == "" && machine.Stack == "" {
		machine.Name = identifier.AvailableMachineName(machine.ID, candidates(existing))
	}
}

func validateMachineVolumeReferences(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	volumes, err := listVolumes(ctx, r)
	if err != nil {
		return err
	}
	return validateMachineVolumeReferencesFromList(machine, volumes)
}

func validateMachineVolumeReferencesFromList(machine domain.Machine, volumes []domain.Volume) error {
	byID := make(map[string]domain.Volume, len(volumes))
	for _, volume := range volumes {
		byID[volume.ID] = volume
	}
	for _, attachment := range machine.Volumes {
		volume, exists := byID[attachment.VolumeID]
		if !exists {
			return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "machine volume was not found", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "volume ID", Value: attachment.VolumeID}}, Hint: "create or restore the volume before creating the machine", Cause: identifier.ErrNotFound}
		}
		if volume.Phase != domain.VolumeReady {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine volume is not ready", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "volume", Value: volume.Name}, {Label: "volume state", Value: string(volume.Phase)}}, Hint: "finish the volume operation before creating the machine"}
		}
		if attachment.Name != "" && attachment.Name != volume.Name || attachment.Path != "" && attachment.Path != volume.Path {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine volume metadata changed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "volume", Value: volume.Name}}, Hint: "resolve the volume again before creating the machine"}
		}
	}
	return nil
}

// ValidateMachineClone applies the source-state precondition enforced again by
// Clone's write transaction. Keeping the diagnostic here lets every command
// adapter use the same catalog contract.
func (*Store) ValidateMachineClone(machine domain.Machine) error {
	if len(machine.Devices) != 0 {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine with native device bindings cannot be cloned", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: "declare a new device and machine in a stack instead"}
	}
	if machine.State == domain.MachineStopped {
		if machine.Runtime == nil {
			return nil
		}
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine cannot be cloned while runtime recovery is required",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: machine.Runtime.Generation}, {Label: "runtime phase", Value: string(machine.Runtime.Phase)}},
			Hint:   "inspect and reconcile the machine runtime before cloning", Cause: ErrMachineRunning,
		}
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine cannot be cloned",
		Fields: []diagnostic.Field{
			{Label: "machine", Value: machine.Name},
			{Label: "current state", Value: string(machine.State)},
			{Label: "required state", Value: "stopped"},
		},
		Hint: fmt.Sprintf("run 'vm stop %s' first", machine.Name), Cause: ErrMachineRunning,
	}
}

func (s *Store) Clone(ctx context.Context, target string, clone domain.Machine) (domain.Machine, error) {
	return s.CloneIf(ctx, target, clone, nil)
}

// CloneIf clones a source only when check still accepts the source snapshot
// inside the catalog write transaction. Application services use this to keep
// storage prepared from one definition from being registered against another.
func (s *Store) CloneIf(ctx context.Context, target string, clone domain.Machine, check func(domain.Machine) error) (domain.Machine, error) {
	var result domain.Machine
	err := s.write(ctx, "clone machine state", func(conn *sql.Conn) error {
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		candidate, err := identifier.Resolve(target, candidates(machines))
		if err != nil {
			return resourceLookupError("machine", target, "ID", "ps -a", err)
		}
		if err := checkMachineConflicts(clone, machines, ""); err != nil {
			return err
		}
		for _, source := range machines {
			if source.ID != candidate.ID {
				continue
			}
			if err := s.ValidateMachineClone(source); err != nil {
				return err
			}
			if check != nil {
				if err := check(source); err != nil {
					return err
				}
			}
			result = source
			result.NICs = append([]domain.MachineNIC(nil), source.NICs...)
			result.Env = maps.Clone(source.Env)
			result.ID = clone.ID
			result.Name = clone.Name
			for index := range result.NICs {
				identity := result.NICs[index].NetworkID
				if result.NICs[index].AttachmentName != "" {
					identity = domain.NamedNICAttachmentID(result.NICs[index].AttachmentName)
				}
				if identity == "" {
					identity = result.NICs[index].NetworkName
				}
				result.NICs[index].MAC = macaddr.ForAttachment(clone.ID, identity)
			}
			result.VsockCID = clone.VsockCID
			result.DiskPath = clone.DiskPath
			result.ConfigDrivePath = clone.ConfigDrivePath
			result.State = domain.MachineStopped
			result.DesiredState = domain.MachineStopped
			result.LastReconciledAt = nil
			result.LastObservedState = ""
			result.ForceStopID = ""
			result.Runtime = nil
			result.BootSetting = nil
			result.BootIntent = nil
			result.Publications = nil
			result.Volumes = nil
			result.ReadinessObservation = nil
			result.HealthObservation = nil
			result.CreatedAt = clone.CreatedAt
			if err := checkMachineConflicts(result, machines, ""); err != nil {
				return err
			}
			if err := insertMachine(ctx, conn, result); err != nil {
				return fmt.Errorf("clone machine %q: %w", clone.Name, err)
			}
			return nil
		}
		return identifier.ErrNotFound
	})
	return result, err
}

// SaveProbeObservation checks boot identity in the same transaction as the saved result.
func (s *Store) SaveProbeObservation(ctx context.Context, id string, obs domain.ProbeObservation) error {
	events := machineEvents{}
	if obs.Kind == "readiness" {
		events = machineEvents{id: id, readinessOnly: true}
	}
	return s.writeWithEvents(ctx, events, "record machine probe observation", func(conn *sql.Conn) error {
		m, err := readMachineByID(ctx, conn, id)
		if err != nil {
			return err
		}
		if m.Runtime == nil || m.Runtime.BootID != obs.BootID {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "probe result is stale", Fields: []diagnostic.Field{{Label: "machine", Value: m.Name}, {Label: "probe", Value: obs.Kind}, {Label: "reason", Value: "machine runtime changed during the probe"}}, Hint: "run the probe again"}
		}
		if obs.Kind == "health" {
			m.HealthObservation = &obs
		} else {
			m.ReadinessObservation = &obs
		}
		return syncMachineObservations(ctx, conn, m)
	})
}

func (s *Store) Update(ctx context.Context, target string, update func(*domain.Machine) error) (domain.Machine, error) {
	return s.updateMachineIntent(ctx, target, "", update)
}

// UpdatePowerIntent verifies ownership in the transaction that arms or
// cancels a boot. A delayed worker cannot replay a superseded operation.
func (s *Store) UpdatePowerIntent(ctx context.Context, target, owner string, update func(*domain.Machine) error) (domain.Machine, error) {
	return s.updateMachineIntent(ctx, target, owner, update)
}
func (s *Store) updateMachineIntent(ctx context.Context, target, owner string, update func(*domain.Machine) error) (domain.Machine, error) {
	var result domain.Machine
	var before runtimeLogState
	err := s.write(ctx, "update machine state", func(conn *sql.Conn) error {
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		candidate, err := identifier.Resolve(target, candidates(machines))
		if err != nil {
			return err
		}
		for _, machine := range machines {
			if machine.ID != candidate.ID {
				continue
			}
			if owner != "" {
				op, err := readPowerOperation(ctx, conn, "WHERE id=?", owner)
				if err != nil {
					return err
				}
				if !op.Status.Active() || op.TargetMachineID != machine.ID {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC power operation no longer owns the machine intent", Fields: []diagnostic.Field{{Label: "operation", Value: owner}, {Label: "machine", Value: machine.ID}}}
				}
			}
			oldID := machine.ID
			before = runtimeLogStateOf(machine.Runtime)
			previousVolumes := make(map[string]struct{}, len(machine.Volumes))
			for _, volume := range machine.Volumes {
				previousVolumes[volume.VolumeID] = struct{}{}
			}
			if err := update(&machine); err != nil {
				return err
			}
			domain.NormalizeMachineNICs(&machine)
			if err := checkMachineConflicts(machine, machines, oldID); err != nil {
				return err
			}
			for _, volume := range machine.Volumes {
				if _, retained := previousVolumes[volume.VolumeID]; !retained {
					// Recheck additions in the attachment transaction. A volume
					// inspected by stack planning may since have begun deletion.
					if err := validateMachineVolumeReferences(ctx, conn, machine); err != nil {
						return err
					}
					break
				}
			}
			if err := updateMachine(ctx, conn, oldID, machine); err != nil {
				return fmt.Errorf("update machine %q: %w", machine.Name, err)
			}
			result = machine
			return nil
		}
		return identifier.ErrNotFound
	})
	if err == nil {
		after := runtimeLogStateOf(result.Runtime)
		if before != after {
			logMachineRuntimeTransition(ctx, "machine runtime state committed", result, before, after)
		}
	}
	return result, err
}

func (s *Store) Resolve(ctx context.Context, target string) (domain.Machine, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.Machine, error) {
		return resolveMachine(ctx, r, target)
	})
}
func resolveMachine(ctx context.Context, r sqlRunner, target string) (domain.Machine, error) {
	// Resolve names and ID prefixes from identities alone. Device peer/TLS
	// hydration belongs only to the selected machine, not every candidate.
	rows, err := r.QueryContext(ctx, `SELECT id, name FROM machines ORDER BY created_at, id`)
	if err != nil {
		return domain.Machine{}, fmt.Errorf("query machine identities: %w", err)
	}
	var identities []identifier.Candidate
	for rows.Next() {
		var item identifier.Candidate
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return domain.Machine{}, closeRows(fmt.Errorf("read machine identity: %w", err), rows)
		}
		identities = append(identities, item)
	}
	if err := closeRows(rows.Err(), rows); err != nil {
		return domain.Machine{}, fmt.Errorf("read machine identities: %w", err)
	}
	candidate, err := identifier.Resolve(target, identities)
	if err != nil {
		return domain.Machine{}, resourceLookupError("machine", target, "ID", "ps -a", err)
	}
	machines, err := queryMachines(ctx, r, `SELECT `+machineColumns+` FROM machines WHERE id = ?`, candidate.ID)
	if err != nil {
		return domain.Machine{}, err
	}
	if len(machines) == 0 {
		return domain.Machine{}, resourceLookupError("machine", target, "ID", "ps -a", identifier.ErrNotFound)
	}
	return machines[0], nil
}

// MachinesByStack hydrates only members of the selected stack for recovery.
func (s *Store) MachinesByStack(ctx context.Context, stack string) ([]domain.Machine, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Machine, error) {
		return queryMachines(ctx, r, `SELECT `+machineColumns+` FROM machines WHERE stack = ? ORDER BY created_at, id`, stack)
	})
}

// MachinesByPublicationEndpoint selects owners without walking unrelated runtimes.
func (s *Store) MachinesByPublicationEndpoint(ctx context.Context, endpoint domain.PublicationEndpoint) ([]domain.Machine, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Machine, error) {
		return queryMachines(ctx, r, `SELECT `+machineColumns+` FROM machines WHERE id IN
(SELECT machine_id FROM machine_port_publications WHERE listen_address = ? AND host_port = ? AND protocol = ?) ORDER BY created_at, id`, endpoint.Address, endpoint.Port, endpoint.Protocol)
	})
}

// MachineByID reads one exact machine without resolving names or ID prefixes.
// Callers that already hold a canonical ID avoid hydrating the whole catalog.
func readMachineByID(ctx context.Context, r sqlRunner, id string) (domain.Machine, error) {
	machines, err := queryMachines(ctx, r, `SELECT `+machineColumns+` FROM machines WHERE id = ?`, id)
	if err != nil {
		return domain.Machine{}, err
	}
	if len(machines) == 0 {
		return domain.Machine{}, identifier.ErrNotFound
	}
	return machines[0], nil
}

func (s *Store) MachineByID(ctx context.Context, id string) (domain.Machine, error) {
	machine, err := readStore(ctx, s, func(r sqlRunner) (domain.Machine, error) {
		return readMachineByID(ctx, r, id)
	})
	if err != nil {
		return domain.Machine{}, resourceLookupError("machine", id, "ID", "ps -a", err)
	}
	return machine, nil
}

func (s *Store) Remove(ctx context.Context, target string) (domain.Machine, error) {
	var removed domain.Machine
	err := s.write(ctx, "remove machine state", func(conn *sql.Conn) error {
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		candidate, err := identifier.Resolve(target, candidates(machines))
		if err != nil {
			return err
		}
		for _, machine := range machines {
			if machine.ID != candidate.ID {
				continue
			}
			if err := s.ValidateMachineRemoval(machine); err != nil {
				return err
			}
			if err := rejectOwnedDeviceMedia(ctx, conn, machine.ID, ""); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `DELETE FROM machines WHERE id = ?`, machine.ID); err != nil {
				return fmt.Errorf("remove machine %q: %w", machine.Name, err)
			}
			removed = machine
			return nil
		}
		return resourceLookupError("machine", target, "ID", "ps -a", identifier.ErrNotFound)
	})
	if err == nil && removed.Runtime != nil {
		logMachineRuntimeTransition(ctx, "machine runtime state removed", removed, runtimeLogStateOf(removed.Runtime), runtimeLogState{})
	}
	return removed, err
}

// ValidateMachineRemoval applies the persistence preconditions enforced again
// by Remove. Application services may use it to validate a planned post-cleanup
// snapshot without mutating the saved machine.
func (*Store) ValidateMachineRemoval(machine domain.Machine) error {
	if len(machine.Publications) != 0 {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine cannot be destroyed while ports are published",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "published ports", Value: strconv.Itoa(len(machine.Publications))}},
			Hint:   fmt.Sprintf("use 'vm rm --force %s' to unpublish its ports and remove it", machine.Name),
		}
	}
	if machine.State != domain.MachineStopped {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine cannot be destroyed",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}, {Label: "required state", Value: "stopped"}},
			Hint:   fmt.Sprintf("run 'vm stop %s' first, or use 'vm rm --force %s'", machine.Name, machine.Name), Cause: ErrMachineRunning,
		}
	}
	if machine.Runtime != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine cannot be destroyed while runtime recovery is required",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: machine.Runtime.Generation}, {Label: "runtime phase", Value: string(machine.Runtime.Phase)}},
			Hint:   "inspect the machine runtime or use force destruction to terminate it first", Cause: ErrMachineRunning,
		}
	}
	return nil
}

// RuntimeSnapshot identifies the exact saved runtime generation inspected by a
// reconciliation pass.
