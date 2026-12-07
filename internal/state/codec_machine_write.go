// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func insertMachine(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if err := rejectStackTeardown(ctx, r, machine.Stack); err != nil {
		return err
	}
	if err := insertMachineRow(ctx, r, machine); err != nil {
		return err
	}
	return syncMachineChildren(ctx, r, machine)
}

// insertMachineRow writes only the machines row; child tables hold the rest.
func insertMachineRow(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	desired := machine.DesiredState
	if desired == "" {
		desired = machine.State
	}
	_, err := r.ExecContext(ctx, `INSERT INTO machines (`+machineColumns+`, desired_state) VALUES (
?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		machine.ID, machine.Name, machine.Image, nullString(machine.BackingImageID), machine.BackingImageHash,
		machine.DiskPath, machine.Arch, machine.BoardType,
		machine.MachineType, machine.CPUModel, machine.SMBIOSManufacturer, machine.SMBIOSProduct, machine.SMBIOSSerial, machine.NICModel,
		machine.Firmware, machine.CPUs, machine.MemoryMiB,
		boolInt(machine.AllowEgress), boolInt(machine.BootOnceNetwork),
		machine.VsockCID, machine.SSHUser, string(machine.State), formatTime(machine.CreatedAt), machine.Stack,
		machine.ConfigDrivePath, nullString(string(desired)),
	)
	if err != nil {
		return err
	}
	if err := syncMachineChildren(ctx, r, machine); err != nil {
		return err
	}
	if err := saveMachineNetbootProtocols(ctx, r, machine, false); err != nil {
		return err
	}
	if err := saveMachineBootOrder(ctx, r, machine, false); err != nil {
		return err
	}
	if err := saveMachineMemoryMerge(ctx, r, machine, false); err != nil {
		return err
	}
	return saveMachineTPM(ctx, r, machine, false)
}

func updateMachineRow(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if err := machine.ValidateDiskAttachments(); err != nil {
		return err
	}
	result, err := r.ExecContext(ctx, `UPDATE machines SET
name = ?, image = ?, backing_image_id = ?, backing_image_hash = ?, disk_path = ?,
arch = ?, board_type = ?, machine_type = ?, cpu_model = ?, smbios_manufacturer = ?, smbios_product = ?, smbios_serial = ?, nic_model = ?, firmware = ?, cpus = ?,
memory_mib = ?, allow_egress = ?, boot_once_network = ?, vsock_cid = ?,
ssh_user = ?, state = ?, created_at = ?,
stack = ?, config_drive_path = ?, force_stop_id = ?, desired_state = COALESCE(NULLIF(?,''),desired_state,NULLIF(state,''))
WHERE id = ?`,
		machine.Name, machine.Image, nullString(machine.BackingImageID), machine.BackingImageHash,
		machine.DiskPath, machine.Arch, machine.BoardType, machine.MachineType, machine.CPUModel, machine.SMBIOSManufacturer, machine.SMBIOSProduct, machine.SMBIOSSerial, machine.NICModel,
		machine.Firmware, machine.CPUs, machine.MemoryMiB,
		boolInt(machine.AllowEgress), boolInt(machine.BootOnceNetwork), machine.VsockCID,
		machine.SSHUser, string(machine.State), formatTime(machine.CreatedAt), machine.Stack,
		machine.ConfigDrivePath, nullString(machine.ForceStopID), machine.DesiredState, machine.ID,
	)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect machine update: %w", err)
	}
	if rows != 1 {
		return fmt.Errorf("machine update affected %d rows, want 1", rows)
	}
	if err := syncMachineChildren(ctx, r, machine); err != nil {
		return err
	}
	if err := saveMachineNetbootProtocols(ctx, r, machine, true); err != nil {
		return err
	}
	if err := saveMachineBootOrder(ctx, r, machine, true); err != nil {
		return err
	}
	if err := saveMachineMemoryMerge(ctx, r, machine, true); err != nil {
		return err
	}
	return saveMachineTPM(ctx, r, machine, true)
}

// saveMachineNetbootProtocols stores the machine's enabled netboot protocols.
// A new machine has nothing to replace: deleting a machine row cascades them.
func saveMachineNetbootProtocols(ctx context.Context, r sqlRunner, machine domain.Machine, replace bool) error {
	if replace {
		if _, err := r.ExecContext(ctx, "DELETE FROM machine_netboot_protocols WHERE machine_id = ?", machine.ID); err != nil {
			return fmt.Errorf("remove machine netboot protocols: %w", err)
		}
	}
	for _, protocol := range machine.NetbootProtocols {
		if _, err := r.ExecContext(ctx, "INSERT INTO machine_netboot_protocols (machine_id, protocol) VALUES (?, ?)", machine.ID, protocol); err != nil {
			return fmt.Errorf("save machine netboot protocols: %w", err)
		}
	}
	return nil
}

// saveMachineMemoryMerge stores whether the machine opts out of QEMU memory
// merging. A new machine has no setting to replace: deleting a machine row
// cascades it.
func saveMachineMemoryMerge(ctx context.Context, r sqlRunner, machine domain.Machine, replace bool) error {
	if replace {
		if _, err := r.ExecContext(ctx, "DELETE FROM machine_memory_merge_disabled WHERE machine_id = ?", machine.ID); err != nil {
			return fmt.Errorf("remove machine memory merge setting: %w", err)
		}
	}
	if !machine.MemoryMergeDisabled {
		return nil
	}
	if _, err := r.ExecContext(ctx, "INSERT INTO machine_memory_merge_disabled (machine_id) VALUES (?)", machine.ID); err != nil {
		return fmt.Errorf("save machine memory merge setting: %w", err)
	}
	return nil
}

// saveMachineTPM stores whether the machine has a persistent TPM. A new machine
// has no setting to replace: deleting a machine row cascades it.
func saveMachineTPM(ctx context.Context, r sqlRunner, machine domain.Machine, replace bool) error {
	if replace {
		if _, err := r.ExecContext(ctx, "DELETE FROM machine_tpm WHERE machine_id = ?", machine.ID); err != nil {
			return fmt.Errorf("remove machine TPM setting: %w", err)
		}
	}
	if !machine.TPM {
		return nil
	}
	if _, err := r.ExecContext(ctx, "INSERT INTO machine_tpm (machine_id) VALUES (?)", machine.ID); err != nil {
		return fmt.Errorf("save machine TPM setting: %w", err)
	}
	return nil
}

func syncMachineChildren(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if err := savePrimaryDiskAttachment(ctx, r, machine); err != nil {
		return err
	}
	if _, err := r.ExecContext(ctx, "DELETE FROM machine_hugetlb WHERE machine_id = ?", machine.ID); err != nil {
		return fmt.Errorf("remove machine HugeTLB setting: %w", err)
	}
	if machine.HugetlbBacked {
		if _, err := r.ExecContext(ctx, "INSERT INTO machine_hugetlb (machine_id) VALUES (?)", machine.ID); err != nil {
			return fmt.Errorf("save machine HugeTLB setting: %w", err)
		}
	}
	if _, err := r.ExecContext(ctx, "DELETE FROM machine_firmware WHERE machine_id = ?", machine.ID); err != nil {
		return fmt.Errorf("remove machine firmware pin: %w", err)
	}
	if machine.FirmwareImage != "" {
		if _, err := r.ExecContext(ctx, "INSERT INTO machine_firmware (machine_id,image,digest) VALUES (?,?,?)", machine.ID, machine.FirmwareImage, machine.FirmwareDigest); err != nil {
			return fmt.Errorf("save machine firmware pin: %w", err)
		}
	}

	if err := syncMachineDevices(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachineEnvironment(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachineNICs(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachineVolumes(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachinePublications(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachineRuntime(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachineBoot(ctx, r, machine); err != nil {
		return err
	}
	if err := syncMachineProbeConfig(ctx, r, machine); err != nil {
		return err
	}
	return syncMachineObservations(ctx, r, machine)
}

func syncMachineVolumes(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if _, err := r.ExecContext(ctx, `DELETE FROM machine_volume_attachments WHERE machine_id = ?`, machine.ID); err != nil {
		return err
	}
	for ordinal, attachment := range machine.Volumes {
		if err := domain.ValidateDiskController(machine.Name, attachment.Name, attachment.Controller); err != nil {
			return err
		}
		if attachment.VolumeID == "" {
			return fmt.Errorf("machine %q has a volume attachment without an ID", machine.Name)
		}
		var name, path, phase, volumeType, ownerBMCID, ownerTargetID string
		if err := r.QueryRowContext(ctx, `SELECT v.name, v.path, v.phase,
CASE WHEN media.volume_id IS NULL THEN 'data' ELSE 'media' END,
COALESCE(bmc_media.bmc_machine_id, ''), COALESCE(media.target_machine_id, '')
FROM volumes v LEFT JOIN media_volumes media ON media.volume_id = v.id
LEFT JOIN bmc_media_volumes bmc_media ON bmc_media.volume_id = v.id
WHERE v.id = ?`, attachment.VolumeID).Scan(&name, &path, &phase, &volumeType, &ownerBMCID, &ownerTargetID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("machine %q volume %q: %w", machine.Name, attachment.VolumeID, identifier.ErrNotFound)
			}
			return fmt.Errorf("inspect volume for machine %q: %w", machine.Name, err)
		}
		if phase != string(domain.VolumeReady) {
			return fmt.Errorf("machine %q volume %q is not ready", machine.Name, name)
		}
		if attachment.Name != "" && attachment.Name != name || attachment.Path != "" && attachment.Path != path {
			return fmt.Errorf("machine %q volume %q metadata changed", machine.Name, name)
		}
		if attachment.Type != "" && string(attachment.Type) != volumeType {
			return fmt.Errorf("machine %q volume %q type changed", machine.Name, name)
		}
		var mediaSlot sql.NullInt64
		if volumeType == string(domain.VolumeTypeMedia) {
			if ownerBMCID == "" || ownerTargetID != machine.ID || !attachment.ReadOnly {
				return fmt.Errorf("machine %q virtual media %q has invalid ownership or access", machine.Name, name)
			}
			mediaSlot = sql.NullInt64{Int64: int64(attachment.MediaSlot), Valid: true}
		}
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_volume_attachments
(machine_id, volume_id, ordinal, read_only, media_slot, controller, attachment_name, attachment_slot) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			machine.ID, attachment.VolumeID, ordinal, boolInt(attachment.ReadOnly), mediaSlot, attachment.Controller, attachment.AttachmentName, attachment.AttachmentSlot); err != nil {
			return fmt.Errorf("attach volume %q to machine %q: %w", name, machine.Name, err)
		}
	}
	return nil
}

func syncMachineEnvironment(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if _, err := r.ExecContext(ctx, `DELETE FROM machine_environment WHERE machine_id = ?`, machine.ID); err != nil {
		return err
	}
	for name, value := range machine.Env {
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_environment (
machine_id, name, value) VALUES (?, ?, ?)`, machine.ID, name, value); err != nil {
			return err
		}
	}
	return nil
}

func syncMachineNICs(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if _, err := r.ExecContext(ctx, `DELETE FROM machine_nics WHERE machine_id = ?`, machine.ID); err != nil {
		return err
	}
	for ordinal, nic := range machine.NICs {
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_nics (
machine_id, ordinal, attachment_id, slot, network_id, network_name, mac, ip, native_device, attachment_name, link_down) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			machine.ID, ordinal, nic.AttachmentID, nic.Slot, nic.NetworkID, nic.NetworkName, nic.MAC, nic.IP, nic.NativeDevice, nic.AttachmentName, nic.LinkDown); err != nil {
			return err
		}
	}
	return nil
}

func syncMachinePublications(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if _, err := r.ExecContext(ctx, `DELETE FROM machine_port_publications WHERE machine_id = ?`, machine.ID); err != nil {
		return err
	}
	for _, publication := range machine.Publications {
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_port_publications (
machine_id, listen_address, host_port, guest_port, protocol) VALUES (?, ?, ?, ?, ?)`,
			machine.ID, publication.ListenAddress, publication.HostPort, publication.GuestPort, publication.Protocol); err != nil {
			return err
		}
	}
	return nil
}

func syncMachineRuntime(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	identity := machine.QEMU
	if machine.Runtime != nil && machine.Runtime.QEMU != nil {
		identity = machine.Runtime.QEMU
	}
	if machine.Runtime != nil && machine.Runtime.QEMU != nil && identity.MachineType != "" {
		if _, err := r.ExecContext(ctx, `UPDATE machines SET machine_type = ? WHERE id = ?`, identity.MachineType, machine.ID); err != nil {
			return err
		}
	}
	encodedIdentity, err := encodeOptionalJSON(identity)
	if err != nil {
		return err
	}
	if identity != nil {
		if _, err := r.ExecContext(ctx, `UPDATE machines SET qemu_runtime = ? WHERE id = ?`, encodedIdentity, machine.ID); err != nil {
			return err
		}
	}
	if err := saveMachineHardware(ctx, r, machine); err != nil {
		return err
	}
	if err := rejectNewStackRuntime(ctx, r, machine); err != nil {
		return err
	}
	if machine.Runtime == nil {
		_, err := r.ExecContext(ctx, `DELETE FROM machine_runtimes WHERE machine_id = ?`, machine.ID)
		return err
	}
	runtime := machine.Runtime
	runtimeIdentity, err := encodeOptionalJSON(runtime.QEMU)
	if err != nil {
		return err
	}
	hardware, err := encodeOptionalJSON(runtime.Hardware)
	if err != nil {
		return err
	}
	volumeAttachments, err := encodeOptionalJSON(runtime.VolumeAttachments)
	if err != nil {
		return err
	}
	accelerator, err := acceleration.Parse(string(runtime.Accelerator))
	if err != nil {
		return stateDecodeError(fmt.Errorf("encode runtime accelerator for machine %q: %w", machine.Name, err))
	}
	if _, err := r.ExecContext(ctx, `INSERT INTO machine_runtimes (
	machine_id, generation, phase, pid_file, pid, process_start_time, host_boot_id, qmp_path, log_path, boot_id, guest_agent_path, serial_path, namespace_pid,
	network_topology_version, accelerator, started_at, hardware, volume_attachments, qemu_runtime
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(machine_id) DO UPDATE SET
	generation = excluded.generation, phase = excluded.phase,
	pid_file = excluded.pid_file, pid = excluded.pid,
	process_start_time = excluded.process_start_time, host_boot_id = excluded.host_boot_id,
	qmp_path = excluded.qmp_path,
log_path = excluded.log_path, boot_id = excluded.boot_id,
	guest_agent_path = excluded.guest_agent_path, serial_path = excluded.serial_path,
namespace_pid = excluded.namespace_pid,
network_topology_version = excluded.network_topology_version,
		accelerator = excluded.accelerator,
		started_at = excluded.started_at, hardware = excluded.hardware, volume_attachments = excluded.volume_attachments, qemu_runtime = excluded.qemu_runtime`, machine.ID, runtime.Generation, runtime.Phase, runtime.PIDFile, runtime.PID, runtime.ProcessStartTime, runtime.HostBootID, runtime.QMPPath,
		runtime.LogPath, runtime.BootID, runtime.GuestAgentPath, runtime.SerialPath,
		runtime.NamespacePID, runtime.NetworkTopologyVersion, accelerator, formatOptionalTime(runtime.StartedAt), hardware, volumeAttachments, runtimeIdentity); err != nil {
		return err
	}
	if _, err := r.ExecContext(ctx, `DELETE FROM machine_runtime_nics WHERE machine_id = ?`, machine.ID); err != nil {
		return err
	}
	for ordinal, nic := range runtime.NICs {
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_runtime_nics (
machine_id, ordinal, attachment_id, slot, network_id, tap, namespace_pid, device_id, netdev_id, phase
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			machine.ID, ordinal, nic.AttachmentID, nic.Slot, nic.NetworkID, nic.Tap, nic.NamespacePID,
			nic.DeviceID, nic.NetdevID, nic.Phase); err != nil {
			return err
		}
	}
	return nil
}

func decodeAccelerator(value sql.NullString) (acceleration.Policy, error) {
	if !value.Valid {
		return acceleration.Auto, nil
	}
	return acceleration.Parse(value.String)
}

func syncMachineProbeConfig(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if machine.ImageProbes == nil && machine.ProbeOverride == nil && machine.Probes == nil {
		_, err := r.ExecContext(ctx, `DELETE FROM machine_probe_configs WHERE machine_id = ?`, machine.ID)
		return err
	}
	imageProbes, err := encodeOptionalJSON(machine.ImageProbes)
	if err != nil {
		return err
	}
	override, err := encodeOptionalJSON(machine.ProbeOverride)
	if err != nil {
		return err
	}
	probes, err := encodeOptionalJSON(machine.Probes)
	if err != nil {
		return err
	}
	_, err = r.ExecContext(ctx, `INSERT INTO machine_probe_configs (
machine_id, image_probes_json, probe_override_json, probes_json) VALUES (?, ?, ?, ?)
ON CONFLICT(machine_id) DO UPDATE SET
image_probes_json = excluded.image_probes_json,
probe_override_json = excluded.probe_override_json,
probes_json = excluded.probes_json`, machine.ID, imageProbes, override, probes)
	return err
}

func syncMachineObservations(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	observations := []struct {
		slot        string
		observation *domain.ProbeObservation
	}{
		{slot: "readiness", observation: machine.ReadinessObservation},
		{slot: "health", observation: machine.HealthObservation},
	}
	for _, entry := range observations {
		observation := entry.observation
		if observation == nil {
			if _, err := r.ExecContext(ctx, `DELETE FROM machine_observations WHERE machine_id = ? AND slot = ?`, machine.ID, entry.slot); err != nil {
				return err
			}
			continue
		}
		var exitCode any
		if observation.ExitCode != nil {
			exitCode = *observation.ExitCode
		}
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_observations (
machine_id, slot, kind, status, observed_at, boot_id, exit_code, detail
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(machine_id, slot) DO UPDATE SET
kind = excluded.kind, status = excluded.status, observed_at = excluded.observed_at,
boot_id = excluded.boot_id, exit_code = excluded.exit_code, detail = excluded.detail`,
			machine.ID, entry.slot, observation.Kind, string(observation.Status),
			formatTime(observation.ObservedAt), observation.BootID, exitCode, observation.Detail); err != nil {
			return err
		}
	}
	return nil
}

func updateMachine(ctx context.Context, r sqlRunner, oldID string, machine domain.Machine) error {
	if machine.ID != oldID {
		return fmt.Errorf("%w: %q to %q", ErrMachineIDChanged, oldID, machine.ID)
	}
	return updateMachineRow(ctx, r, machine)
}
