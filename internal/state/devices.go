// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func (s *Store) ListDevices(ctx context.Context) ([]domain.VirtualDevice, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.VirtualDevice, error) { return listDevices(ctx, r) })
}

func (s *Store) ResolveDevice(ctx context.Context, target string) (domain.VirtualDevice, error) {
	devices, err := s.ListDevices(ctx)
	if err != nil {
		return domain.VirtualDevice{}, err
	}
	candidates := make([]identifier.Candidate, len(devices))
	byID := make(map[string]int, len(devices))
	for i, dev := range devices {
		candidates[i] = identifier.Candidate{ID: dev.ID, Name: dev.Name}
		byID[dev.ID] = i
	}
	match, err := identifier.Resolve(target, candidates)
	if errors.Is(err, identifier.ErrNotFound) {
		return domain.VirtualDevice{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "virtual device not found", Fields: []diagnostic.Field{{Label: "device", Value: target}}, Hint: "run 'vm stack build' to prepare the device declaration", Cause: err}
	}
	if err != nil {
		return domain.VirtualDevice{}, resourceLookupError("device", target, "ID", "device list", err)
	}
	return devices[byID[match.ID]], nil
}

func listDevices(ctx context.Context, r sqlRunner) ([]domain.VirtualDevice, error) {
	rows, err := r.QueryContext(ctx, `SELECT id, name, stack, build, library, descriptor, phase, image, image_digest, lifecycle_epoch, parameters FROM virtual_devices ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var result []domain.VirtualDevice
	for rows.Next() {
		var d domain.VirtualDevice
		var descriptor, parameters string
		if err := rows.Scan(&d.ID, &d.Name, &d.Stack, &d.Build, &d.Library, &descriptor, &d.Phase, &d.Image, &d.ImageDigest, &d.LifecycleEpoch, &parameters); err != nil {
			return nil, closeRows(err, rows)
		}
		if err := json.Unmarshal([]byte(descriptor), &d.Descriptor); err != nil {
			return nil, closeRows(stateDecodeError(err), rows)
		}
		if err := json.Unmarshal([]byte(parameters), &d.Parameters); err != nil {
			return nil, closeRows(stateDecodeError(err), rows)
		}
		result = append(result, d)
	}
	if err := closeRows(rows.Err(), rows); err != nil {
		return nil, err
	}
	for i := range result {
		ports, err := loadDevicePorts(ctx, r, result[i].ID)
		if err != nil {
			return nil, err
		}
		result[i].Ports = ports
		if err := result[i].HydrateLocalPeers(); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func loadDevicePorts(ctx context.Context, r sqlRunner, id string) ([]domain.DevicePort, error) {
	rows, err := r.QueryContext(ctx, `SELECT p.port, p.binding_id, p.policy, p.offer, COALESCE(b.machine_id, ''), COALESCE(b.lifecycle, '[]')
FROM virtual_device_ports p LEFT JOIN machine_device_bindings b ON b.device_id = p.device_id AND b.port = p.port
WHERE p.device_id = ? ORDER BY p.port`, id)
	if err != nil {
		return nil, err
	}
	var result []domain.DevicePort
	for rows.Next() {
		var p domain.DevicePort
		var policy, grants string
		if err := rows.Scan(&p.Name, &p.BindingID, &policy, &p.Offer, &p.MachineID, &grants); err != nil {
			return nil, closeRows(err, rows)
		}
		if err := json.Unmarshal([]byte(policy), &p.Policy); err != nil {
			return nil, closeRows(stateDecodeError(err), rows)
		}
		if err := json.Unmarshal([]byte(grants), &p.Lifecycle); err != nil {
			return nil, closeRows(stateDecodeError(err), rows)
		}
		p.PeerID, p.Network, p.Address, p.Server = p.Policy.PeerID, p.Policy.Network, p.Policy.Address, p.Policy.Server
		result = append(result, p)
	}
	return result, closeRows(rows.Err(), rows)
}

func (s *Store) AddDevice(ctx context.Context, d domain.VirtualDevice) error {
	return s.write(ctx, "register virtual device", func(r *sql.Conn) error {
		if err := rejectStackTeardown(ctx, r, d.Stack); err != nil {
			return err
		}
		descriptor, err := json.Marshal(d.Descriptor)
		if err != nil {
			return err
		}
		parameters, err := json.Marshal(d.Parameters)
		if err != nil {
			return err
		}
		if _, err := r.ExecContext(ctx, `INSERT INTO virtual_devices(id,name,stack,build,library,descriptor,image,image_digest,parameters) VALUES(?,?,?,?,?,?,?,?,?)`, d.ID, d.Name, d.Stack, d.Build, d.Library, string(descriptor), d.Image, d.ImageDigest, string(parameters)); err != nil {
			return err
		}
		for _, p := range d.Ports {
			policy, err := json.Marshal(p.Policy) // #nosec G117 -- persist generated peer credentials in the owner-only state database; inspection excludes Policy.
			if err != nil {
				return err
			}
			if _, err := r.ExecContext(ctx, `INSERT INTO virtual_device_ports(device_id,port,binding_id,policy) VALUES(?,?,?,?)`, d.ID, p.Name, p.BindingID, string(policy)); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetDevicePeer deliberately requires an unattached port. Checking and changing
// authorization in the same transaction prevents pairing/start races. A future
// live-repair API can acquire machine lifecycle claims and revoke active sessions.
func (s *Store) SetDevicePeer(ctx context.Context, deviceID, port, expectedOffer, offer string, expectedPolicy, policy transport.Config) error {
	return s.write(ctx, "authorize virtual device peer", func(r *sql.Conn) error {
		if err := requireReadyDevice(ctx, r, deviceID); err != nil {
			return err
		}
		var stack, descriptor string
		if err := r.QueryRowContext(ctx, `SELECT stack, descriptor FROM virtual_devices WHERE id = ?`, deviceID).Scan(&stack, &descriptor); err != nil {
			return err
		}
		if err := rejectStackTeardown(ctx, r, stack); err != nil {
			return err
		}
		var d domain.DeviceDescriptor
		if err := json.Unmarshal([]byte(descriptor), &d); err != nil {
			return stateDecodeError(err)
		}
		if len(d.Ports) != 2 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "cross-catalog device pairing requires a two-port device"}
		}
		var attached int
		if err := r.QueryRowContext(ctx, `SELECT count(*) FROM machine_device_bindings WHERE device_id = ? AND port = ?`, deviceID, port).Scan(&attached); err != nil {
			return err
		}
		if attached != 0 {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device port is already attached", Hint: "configure device pairing before running 'vm stack up'"}
		}
		encoded, err := json.Marshal(policy) // #nosec G117 -- persist generated peer credentials in the owner-only state database; inspection excludes Policy.
		if err != nil {
			return err
		}
		expected, err := json.Marshal(expectedPolicy) // #nosec G117 -- compare private state inside SQLite without exposing it in output or arguments.
		if err != nil {
			return err
		}
		result, err := r.ExecContext(ctx, `UPDATE virtual_device_ports SET policy = ?, offer = ? WHERE device_id = ? AND port = ? AND offer = ? AND binding_id = ? AND policy = ?`, string(encoded), offer, deviceID, port, expectedOffer, policy.BindingID, string(expected))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device pairing changed during operation", Hint: "inspect the device and retry"}
		}
		return nil
	})
}

func syncMachineDevices(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	// Preserve existing bindings during lifecycle saves, but fence new bindings
	// before deleting/reinserting the normalized child rows.
	for _, a := range machine.Devices {
		if err := requireReadyDevice(ctx, r, a.DeviceID); err != nil {
			return err
		}
		var exists int
		if err := r.QueryRowContext(ctx, `SELECT count(*) FROM machine_device_bindings WHERE machine_id=? AND name=? AND device_id=? AND port=?`, machine.ID, a.Name, a.DeviceID, a.Port).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if err := rejectStackTeardown(ctx, r, machine.Stack); err != nil {
				return err
			}
		}
	}
	if _, err := r.ExecContext(ctx, `DELETE FROM machine_device_bindings WHERE machine_id = ?`, machine.ID); err != nil {
		return err
	}
	for _, a := range machine.Devices {
		var source, library, stack string
		if err := r.QueryRowContext(ctx, `SELECT name,library,stack FROM virtual_devices WHERE id = ?`, a.DeviceID).Scan(&source, &library, &stack); err != nil {
			return err
		}
		if a.Name == "" || a.Source != source || a.Library != library || machine.Stack != stack {
			return fmt.Errorf("machine device binding metadata changed: %w", identifier.ErrNotFound)
		}
		var offer string
		if err := r.QueryRowContext(ctx, `SELECT offer FROM virtual_device_ports WHERE device_id=? AND port=?`, a.DeviceID, a.Port).Scan(&offer); err != nil {
			return err
		}
		if offer != "" {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device pairing is incomplete", Hint: "complete or cancel the device pairing offer before attaching it"}
		}
		grants, err := json.Marshal(a.Lifecycle)
		if err != nil {
			return err
		}
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_device_bindings(machine_id,name,device_id,port,lifecycle,pci_address) VALUES(?,?,?,?,?,?)`, machine.ID, a.Name, a.DeviceID, a.Port, string(grants), a.PCIAddress); err != nil {
			return err
		}
	}
	return nil
}

func hydrateMachineDevices(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	rows, err := r.QueryContext(ctx, `SELECT b.name,b.device_id,d.name,b.port,d.library,d.descriptor,p.policy,b.lifecycle,b.pci_address,d.parameters
FROM machine_device_bindings b JOIN virtual_devices d ON d.id=b.device_id
JOIN virtual_device_ports p ON p.device_id=b.device_id AND p.port=b.port WHERE b.machine_id=? ORDER BY b.name`, machine.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var a domain.DeviceAttachment
		var descriptor, policy, grants, parameters string
		if err := rows.Scan(&a.Name, &a.DeviceID, &a.Source, &a.Port, &a.Library, &descriptor, &policy, &grants, &a.PCIAddress, &parameters); err != nil {
			return closeRows(err, rows)
		}
		if err := json.Unmarshal([]byte(descriptor), &a.Descriptor); err != nil {
			return closeRows(stateDecodeError(err), rows)
		}
		if err := json.Unmarshal([]byte(policy), &a.Policy); err != nil {
			return closeRows(stateDecodeError(err), rows)
		}
		if err := json.Unmarshal([]byte(grants), &a.Lifecycle); err != nil {
			return closeRows(stateDecodeError(err), rows)
		}
		if err := json.Unmarshal([]byte(parameters), &a.Parameters); err != nil {
			return closeRows(stateDecodeError(err), rows)
		}
		machine.Devices = append(machine.Devices, a)
	}
	// Close the binding query before loading membership on this connection.
	if err := closeRows(rows.Err(), rows); err != nil {
		return err
	}
	devices := make(map[string]domain.VirtualDevice)
	for i := range machine.Devices {
		a := &machine.Devices[i]
		if len(a.Descriptor.Ports) < 3 {
			continue
		}
		d, ok := devices[a.DeviceID]
		if !ok {
			ports, err := loadDevicePorts(ctx, r, a.DeviceID)
			if err != nil {
				return err
			}
			d = domain.VirtualDevice{ID: a.DeviceID, Descriptor: a.Descriptor, Ports: ports}
			if err := d.HydrateLocalPeers(); err != nil {
				return err
			}
			devices[a.DeviceID] = d
		}
		for _, p := range d.Ports {
			if p.Name == a.Port {
				a.Peers = p.Peers
			}
		}
	}
	return nil
}
