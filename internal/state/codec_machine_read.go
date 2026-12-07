// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func listMachines(ctx context.Context, r sqlRunner) ([]domain.Machine, error) {
	return queryMachines(ctx, r, `SELECT `+machineColumns+` FROM machines ORDER BY created_at, id`)
}

func queryMachines(ctx context.Context, r sqlRunner, query string, args ...any) ([]domain.Machine, error) {
	rows, err := r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query machines: %w", err)
	}
	var machines []domain.Machine
	for rows.Next() {
		machine, err := scanMachine(rows)
		if err != nil {
			return nil, closeRows(err, rows)
		}
		machines = append(machines, machine)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close machine rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read machines: %w", err)
	}
	for index := range machines {
		if err := hydrateMachine(ctx, r, &machines[index]); err != nil {
			return nil, err
		}
	}
	return machines, nil
}

type scanner interface{ Scan(...any) error }

func scanMachine(row scanner) (domain.Machine, error) {
	var machine domain.Machine
	var backingImageID sql.NullString
	var allowEgress, bootOnce int
	var state, createdAt string
	err := row.Scan(
		&machine.ID, &machine.Name, &machine.Image, &backingImageID, &machine.BackingImageHash,
		&machine.DiskPath, &machine.Arch, &machine.BoardType,
		&machine.MachineType, &machine.CPUModel, &machine.SMBIOSManufacturer, &machine.SMBIOSProduct, &machine.SMBIOSSerial, &machine.NICModel,
		&machine.Firmware, &machine.CPUs, &machine.MemoryMiB,
		&allowEgress, &bootOnce, &machine.VsockCID,
		&machine.SSHUser, &state, &createdAt, &machine.Stack,
		&machine.ConfigDrivePath,
	)
	if err != nil {
		return machine, stateDecodeError(fmt.Errorf("decode machine row: %w", err))
	}
	if backingImageID.Valid {
		machine.BackingImageID = backingImageID.String
	}
	machine.AllowEgress = allowEgress != 0
	machine.BootOnceNetwork = bootOnce != 0
	machine.State = domain.MachineState(state)
	machine.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return machine, stateDecodeError(fmt.Errorf("decode machine %q creation time: %w", machine.Name, err))
	}
	return machine, nil
}

func hydrateMachine(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	var identity, reconciled sql.NullString
	if err := r.QueryRowContext(ctx, `SELECT qemu_runtime, CASE WHEN force_stop_id IS NOT NULL THEN 'stopped' ELSE COALESCE(desired_state,state) END, last_reconciled_at, COALESCE(last_observed_state,''), COALESCE(force_stop_id,''), desired_revision FROM machines WHERE id = ?`, machine.ID).Scan(&identity, &machine.DesiredState, &reconciled, &machine.LastObservedState, &machine.ForceStopID, &machine.DesiredRevision); err != nil {
		return err
	}
	if reconciled.Valid {
		at, err := parseTime(reconciled.String)
		if err != nil {
			return stateDecodeError(err)
		}
		machine.LastReconciledAt = &at
	}
	if err := decodeOptionalJSON(identity, &machine.QEMU); err != nil {
		return stateDecodeError(fmt.Errorf("decode machine QEMU runtime: %w", err))
	}
	if err := loadPrimaryDiskAttachment(ctx, r, machine); err != nil {
		return err
	}
	if err := loadMachineHardware(ctx, r, machine); err != nil {
		return err
	}
	if err := r.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM machine_hugetlb WHERE machine_id = ?)", machine.ID).Scan(&machine.HugetlbBacked); err != nil {
		return fmt.Errorf("load machine HugeTLB setting: %w", err)
	}
	if err := loadMachineBootOrder(ctx, r, machine); err != nil {
		return err
	}
	if err := r.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM machine_memory_merge_disabled WHERE machine_id = ?)", machine.ID).Scan(&machine.MemoryMergeDisabled); err != nil {
		return fmt.Errorf("load machine memory merge setting: %w", err)
	}
	if err := loadMachineNetbootProtocols(ctx, r, machine); err != nil {
		return err
	}
	if err := r.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM machine_tpm WHERE machine_id = ?)", machine.ID).Scan(&machine.TPM); err != nil {
		return fmt.Errorf("load machine TPM setting: %w", err)
	}
	err := r.QueryRowContext(ctx, "SELECT image,digest FROM machine_firmware WHERE machine_id = ?", machine.ID).Scan(&machine.FirmwareImage, &machine.FirmwareDigest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load machine firmware pin: %w", err)
	}

	if err := hydrateMachineDevices(ctx, r, machine); err != nil {
		return err
	}
	environmentRows, err := r.QueryContext(ctx, `SELECT name, value
FROM machine_environment WHERE machine_id = ? ORDER BY name`, machine.ID)
	if err != nil {
		return fmt.Errorf("load environment for machine %q: %w", machine.Name, err)
	}
	for environmentRows.Next() {
		var name, value string
		if err := environmentRows.Scan(&name, &value); err != nil {
			primary := stateDecodeError(fmt.Errorf("decode environment for machine %q: %w", machine.Name, err))
			return closeRows(primary, environmentRows)
		}
		if machine.Env == nil {
			machine.Env = make(map[string]string)
		}
		machine.Env[name] = value
	}
	if err := environmentRows.Close(); err != nil {
		return fmt.Errorf("close environment for machine %q: %w", machine.Name, err)
	}
	if err := environmentRows.Err(); err != nil {
		return fmt.Errorf("read environment for machine %q: %w", machine.Name, err)
	}
	publicationRows, err := r.QueryContext(ctx, `SELECT listen_address, host_port, guest_port, protocol
FROM machine_port_publications WHERE machine_id = ? ORDER BY protocol, host_port, listen_address`, machine.ID)
	if err != nil {
		return fmt.Errorf("load port publications for machine %q: %w", machine.Name, err)
	}
	for publicationRows.Next() {
		var publication domain.PortPublication
		if err := publicationRows.Scan(&publication.ListenAddress, &publication.HostPort, &publication.GuestPort, &publication.Protocol); err != nil {
			primary := stateDecodeError(fmt.Errorf("decode port publication for machine %q: %w", machine.Name, err))
			return closeRows(primary, publicationRows)
		}
		machine.Publications = append(machine.Publications, publication)
	}
	if err := publicationRows.Close(); err != nil {
		return fmt.Errorf("close port publications for machine %q: %w", machine.Name, err)
	}
	if err := publicationRows.Err(); err != nil {
		return fmt.Errorf("read port publications for machine %q: %w", machine.Name, err)
	}
	nicRows, err := r.QueryContext(ctx, `SELECT attachment_id, slot, network_id, network_name, mac, ip, native_device, attachment_name, link_down
FROM machine_nics WHERE machine_id = ? ORDER BY ordinal`, machine.ID)
	if err != nil {
		return fmt.Errorf("load NICs for machine %q: %w", machine.Name, err)
	}
	for nicRows.Next() {
		var nic domain.MachineNIC
		if err := nicRows.Scan(&nic.AttachmentID, &nic.Slot, &nic.NetworkID, &nic.NetworkName, &nic.MAC, &nic.IP, &nic.NativeDevice, &nic.AttachmentName, &nic.LinkDown); err != nil {
			primary := stateDecodeError(fmt.Errorf("decode NIC for machine %q: %w", machine.Name, err))
			return closeRows(primary, nicRows)
		}
		machine.NICs = append(machine.NICs, nic)
	}
	if err := nicRows.Close(); err != nil {
		return fmt.Errorf("close NICs for machine %q: %w", machine.Name, err)
	}
	if err := nicRows.Err(); err != nil {
		return fmt.Errorf("read NICs for machine %q: %w", machine.Name, err)
	}
	volumeRows, err := r.QueryContext(ctx, `SELECT v.id, v.name,
CASE WHEN media.volume_id IS NULL THEN 'data' ELSE 'media' END,
v.path, a.read_only, COALESCE(bmc_media.bmc_machine_id, ''),
COALESCE(media.target_machine_id, ''), COALESCE(media.content_sha256, ''), v.size_bytes, a.media_slot, a.controller, a.attachment_name, a.attachment_slot
FROM machine_volume_attachments a
JOIN volumes v ON v.id = a.volume_id
LEFT JOIN media_volumes media ON media.volume_id = v.id
LEFT JOIN bmc_media_volumes bmc_media ON bmc_media.volume_id = v.id
WHERE a.machine_id = ? ORDER BY a.ordinal`, machine.ID)
	if err != nil {
		return fmt.Errorf("load volumes for machine %q: %w", machine.Name, err)
	}
	for volumeRows.Next() {
		var attachment domain.VolumeAttachment
		var readOnly int
		var mediaSlot sql.NullInt64
		var attachmentSlot sql.NullInt64
		if err := volumeRows.Scan(&attachment.VolumeID, &attachment.Name, &attachment.Type,
			&attachment.Path, &readOnly, &attachment.OwnerBMCID, &attachment.OwnerTargetID, &attachment.ContentSHA256, &attachment.SizeBytes, &mediaSlot, &attachment.Controller, &attachment.AttachmentName, &attachmentSlot); err != nil {
			primary := stateDecodeError(fmt.Errorf("decode volume for machine %q: %w", machine.Name, err))
			return closeRows(primary, volumeRows)
		}
		if err := domain.ValidateDiskController(machine.Name, attachment.Name, attachment.Controller); err != nil {
			return closeRows(stateDecodeError(err), volumeRows)
		}
		attachment.ReadOnly = readOnly != 0
		if attachmentSlot.Valid {
			slot := int(attachmentSlot.Int64)
			attachment.AttachmentSlot = &slot
		}
		if attachment.Type != domain.VolumeTypeData && attachment.Type != domain.VolumeTypeMedia {
			primary := stateDecodeError(fmt.Errorf("decode volume type for machine %q: %q", machine.Name, attachment.Type))
			return closeRows(primary, volumeRows)
		}
		if attachment.Type == domain.VolumeTypeMedia && (!attachment.ReadOnly || attachment.OwnerTargetID != machine.ID || attachment.OwnerBMCID == "") {
			primary := stateDecodeError(fmt.Errorf("decode virtual media ownership for machine %q", machine.Name))
			return closeRows(primary, volumeRows)
		}
		if mediaSlot.Valid != (attachment.Type == domain.VolumeTypeMedia) {
			primary := stateDecodeError(fmt.Errorf("decode virtual media slot for machine %q volume %q", machine.Name, attachment.Name))
			return closeRows(primary, volumeRows)
		}
		attachment.MediaSlot = int(mediaSlot.Int64)
		machine.Volumes = append(machine.Volumes, attachment)
	}
	if err := volumeRows.Close(); err != nil {
		return fmt.Errorf("close volumes for machine %q: %w", machine.Name, err)
	}
	if err := volumeRows.Err(); err != nil {
		return fmt.Errorf("read volumes for machine %q: %w", machine.Name, err)
	}
	var runtime domain.Runtime
	var runtimeAccelerator sql.NullString
	var runtimeStartedAt string
	var hardware, volumeAttachments, qemuIdentity sql.NullString
	err = r.QueryRowContext(ctx, `SELECT generation, phase, pid_file, pid, process_start_time, host_boot_id, qmp_path, log_path, boot_id,
	guest_agent_path, serial_path, namespace_pid, network_topology_version, accelerator, started_at, hardware, volume_attachments, qemu_runtime FROM machine_runtimes WHERE machine_id = ?`, machine.ID).Scan(
		&runtime.Generation, &runtime.Phase,
		&runtime.PIDFile, &runtime.PID, &runtime.ProcessStartTime, &runtime.HostBootID,
		&runtime.QMPPath, &runtime.LogPath, &runtime.BootID,
		&runtime.GuestAgentPath, &runtime.SerialPath, &runtime.NamespacePID,
		&runtime.NetworkTopologyVersion, &runtimeAccelerator, &runtimeStartedAt, &hardware, &volumeAttachments, &qemuIdentity,
	)
	if err == nil {
		if err := decodeOptionalJSON(qemuIdentity, &runtime.QEMU); err != nil {
			return stateDecodeError(fmt.Errorf("decode launch QEMU runtime: %w", err))
		}
		if err := decodeOptionalJSON(hardware, &runtime.Hardware); err != nil {
			return stateDecodeError(fmt.Errorf("decode runtime hardware: %w", err))
		}
		if err := decodeOptionalJSON(volumeAttachments, &runtime.VolumeAttachments); err != nil {
			return stateDecodeError(fmt.Errorf("decode runtime volume attachments: %w", err))
		}
		runtime.Accelerator, err = decodeAccelerator(runtimeAccelerator)
		if err != nil {
			return stateDecodeError(fmt.Errorf("decode runtime accelerator for machine %q: %w", machine.Name, err))
		}
		if runtimeStartedAt != "" {
			runtime.StartedAt, err = parseTime(runtimeStartedAt)
			if err != nil {
				return stateDecodeError(fmt.Errorf("decode runtime start time for machine %q: %w", machine.Name, err))
			}
		}
		runtimeRows, rowsErr := r.QueryContext(ctx, `SELECT attachment_id, slot, network_id, tap, namespace_pid, device_id, netdev_id, phase
FROM machine_runtime_nics WHERE machine_id = ? ORDER BY ordinal`, machine.ID)
		if rowsErr != nil {
			return fmt.Errorf("load runtime NICs for machine %q: %w", machine.Name, rowsErr)
		}
		for runtimeRows.Next() {
			var nic domain.RuntimeNIC
			if scanErr := runtimeRows.Scan(&nic.AttachmentID, &nic.Slot, &nic.NetworkID, &nic.Tap, &nic.NamespacePID, &nic.DeviceID, &nic.NetdevID, &nic.Phase); scanErr != nil {
				primary := stateDecodeError(fmt.Errorf("decode runtime NIC for machine %q: %w", machine.Name, scanErr))
				return closeRows(primary, runtimeRows)
			}
			runtime.NICs = append(runtime.NICs, nic)
		}
		if closeErr := runtimeRows.Close(); closeErr != nil {
			return fmt.Errorf("close runtime NICs for machine %q: %w", machine.Name, closeErr)
		}
		if rowsErr := runtimeRows.Err(); rowsErr != nil {
			return fmt.Errorf("read runtime NICs for machine %q: %w", machine.Name, rowsErr)
		}
		machine.Runtime = &runtime
	} else if err != sql.ErrNoRows {
		return fmt.Errorf("load runtime for machine %q: %w", machine.Name, err)
	}

	if err := hydrateMachineBoot(ctx, r, machine); err != nil {
		return err
	}
	var imageProbes, override, probes sql.NullString
	err = r.QueryRowContext(ctx, `SELECT image_probes_json, probe_override_json, probes_json
FROM machine_probe_configs WHERE machine_id = ?`, machine.ID).Scan(&imageProbes, &override, &probes)
	if err == nil {
		if err := decodeOptionalJSON(imageProbes, &machine.ImageProbes); err != nil {
			return stateDecodeError(fmt.Errorf("decode image probes for machine %q: %w", machine.Name, err))
		}
		if err := decodeOptionalJSON(override, &machine.ProbeOverride); err != nil {
			return stateDecodeError(fmt.Errorf("decode probe override for machine %q: %w", machine.Name, err))
		}
		if err := decodeOptionalJSON(probes, &machine.Probes); err != nil {
			return stateDecodeError(fmt.Errorf("decode effective probes for machine %q: %w", machine.Name, err))
		}
	} else if err != sql.ErrNoRows {
		return fmt.Errorf("load probes for machine %q: %w", machine.Name, err)
	}

	rows, err := r.QueryContext(ctx, `SELECT slot, kind, status, observed_at, boot_id, exit_code, detail
FROM machine_observations WHERE machine_id = ? ORDER BY slot`, machine.ID)
	if err != nil {
		return fmt.Errorf("load observations for machine %q: %w", machine.Name, err)
	}
	for rows.Next() {
		var slot, status, observedAt string
		var observation domain.ProbeObservation
		var exitCode sql.NullInt64
		if err := rows.Scan(&slot, &observation.Kind, &status, &observedAt, &observation.BootID, &exitCode, &observation.Detail); err != nil {
			primary := stateDecodeError(fmt.Errorf("decode observation for machine %q: %w", machine.Name, err))
			return closeRows(primary, rows)
		}
		observation.Status = domain.ProbeStatus(status)
		observation.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			primary := stateDecodeError(fmt.Errorf("decode observation time for machine %q: %w", machine.Name, err))
			return closeRows(primary, rows)
		}
		if exitCode.Valid {
			value := int(exitCode.Int64)
			observation.ExitCode = &value
		}
		if machine.Runtime == nil || observation.BootID != machine.Runtime.BootID {
			continue
		}
		switch slot {
		case "readiness":
			machine.ReadinessObservation = &observation
		case "health":
			machine.HealthObservation = &observation
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close observations for machine %q: %w", machine.Name, err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read observations for machine %q: %w", machine.Name, err)
	}
	return nil
}

func closeRows(primary error, rows *sql.Rows) error {
	return errors.Join(primary, rows.Close())
}

// loadMachineNetbootProtocols reads the machine's enabled netboot protocols,
// sorted. No rows is the firmware default.
func loadMachineNetbootProtocols(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	rows, err := r.QueryContext(ctx, "SELECT protocol FROM machine_netboot_protocols WHERE machine_id = ? ORDER BY protocol", machine.ID)
	if err != nil {
		return fmt.Errorf("load machine netboot protocols: %w", err)
	}
	defer rows.Close()
	machine.NetbootProtocols = nil
	for rows.Next() {
		var protocol string
		if err := rows.Scan(&protocol); err != nil {
			return fmt.Errorf("load machine netboot protocols: %w", err)
		}
		machine.NetbootProtocols = append(machine.NetbootProtocols, protocol)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load machine netboot protocols: %w", err)
	}
	return nil
}
