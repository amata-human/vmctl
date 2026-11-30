// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

var (
	ErrNameExists       = errors.New("machine name already exists")
	ErrNetworkExists    = errors.New("network name already exists")
	ErrNetworkInUse     = errors.New("network is in use")
	ErrMachineRunning   = errors.New("machine must be stopped before it can be destroyed")
	ErrMachineIDChanged = errors.New("machine ID cannot be changed")
	ErrCIDExists        = errors.New("machine vsock CID already exists")
	ErrMACExists        = errors.New("machine MAC address already exists on network")
	ErrImageInUse       = errors.New("image is in use")
)

func placeholders(count int) string {
	if count < 1 {
		return "NULL"
	}
	result := "?"
	for index := 1; index < count; index++ {
		result += ", ?"
	}
	return result
}
func candidates(machines []domain.Machine) []identifier.Candidate {
	result := make([]identifier.Candidate, 0, len(machines))
	for _, machine := range machines {
		result = append(result, identifier.Candidate{ID: machine.ID, Name: machine.Name})
	}
	return result
}

func resolveNetworkCandidate(target string, networks []domain.Network) (identifier.Candidate, error) {
	items := make([]identifier.Candidate, 0, len(networks))
	for _, network := range networks {
		items = append(items, identifier.Candidate{ID: network.ID, Name: network.Name})
	}
	return identifier.Resolve(target, items)
}

func checkMachineConflicts(machine domain.Machine, existing []domain.Machine, excludeID string) error {
	for index, publication := range machine.Publications {
		address, err := domain.ParsePublicationAddress(publication.ListenAddress)
		if err != nil {
			return err
		}
		if address.String() != publication.ListenAddress {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "publication bind address is not in canonical form",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "received address", Value: publication.ListenAddress}, {Label: "expected address", Value: address.String()}}}
		}
		if (publication.Protocol != "tcp" && publication.Protocol != "udp") || publication.HostPort < 1 || publication.HostPort > 65535 || publication.GuestPort < 1 || publication.GuestPort > 65535 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "port publication is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "host endpoint", Value: publication.Endpoint().HostPort()}, {Label: "guest endpoint", Value: fmt.Sprintf("%d/%s", publication.GuestPort, publication.Protocol)}}}
		}
		for _, earlier := range machine.Publications[:index] {
			if earlier.Endpoint().ConflictsWith(publication.Endpoint()) {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "host port is already published", Fields: []diagnostic.Field{{Label: "host endpoint", Value: publication.Endpoint().HostPort()}, {Label: "existing machine", Value: machine.Name}, {Label: "existing guest port", Value: strconv.Itoa(publication.GuestPort)}}, Hint: "choose another host port or remove the existing publication"}
			}
		}
		for _, other := range existing {
			if other.ID == excludeID {
				continue
			}
			for _, occupied := range other.Publications {
				if publication.Endpoint().ConflictsWith(occupied.Endpoint()) {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "host port is already published", Fields: []diagnostic.Field{{Label: "host endpoint", Value: publication.Endpoint().HostPort()}, {Label: "existing machine", Value: other.Name}, {Label: "existing guest port", Value: strconv.Itoa(occupied.GuestPort)}}, Hint: "choose another host port or remove the existing publication"}
				}
			}
		}
	}
	networks := make(map[string]struct{}, len(machine.NICs))
	attachmentNames := make(map[string]bool)
	macs := make(map[string]struct{}, len(machine.NICs))
	nativeBindings := make(map[string]bool)
	for _, nic := range machine.NICs {
		if nic.NativeDevice != "" {
			found := false
			for _, attached := range machine.Devices {
				found = found || attached.Name == nic.NativeDevice
			}
			if !found || nativeBindings[nic.NativeDevice] {
				return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native device network binding is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "attachment", Value: nic.NativeDevice}}}
			}
			nativeBindings[nic.NativeDevice] = true
		}
		networkIdentity := nic.NetworkID
		if networkIdentity == "" {
			networkIdentity = nic.NetworkName
		}
		if nic.AttachmentName != "" {
			if attachmentNames[nic.AttachmentName] {
				return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "NIC attachment name is duplicated", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "attachment", Value: nic.AttachmentName}}}
			}
			attachmentNames[nic.AttachmentName] = true
		} else if _, duplicate := networks[networkIdentity]; duplicate {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network is attached more than once", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}}, Hint: "specify each network only once"}
		}
		if nic.AttachmentName == "" {
			networks[networkIdentity] = struct{}{}
		}
		if nic.MAC != "" {
			if _, duplicate := macs[nic.MAC]; duplicate {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "MAC address is used by more than one NIC", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "MAC address", Value: nic.MAC}}, Cause: ErrMACExists}
			}
			macs[nic.MAC] = struct{}{}
		}
	}
	volumes := make(map[string]struct{}, len(machine.Volumes))
	for _, attachment := range machine.Volumes {
		if attachment.VolumeID == "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "volume attachment is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "missing field", Value: "volume ID"}}}
		}
		if _, duplicate := volumes[attachment.VolumeID]; duplicate {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "volume is attached more than once", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "volume", Value: attachment.Name}}, Hint: "attach each volume only once"}
		}
		volumes[attachment.VolumeID] = struct{}{}
		for _, other := range existing {
			if other.ID == excludeID {
				continue
			}
			for _, occupied := range other.Volumes {
				if occupied.VolumeID == attachment.VolumeID {
					return &diagnostic.Error{
						Code: diagnostic.CodeConflict, Summary: "volume is already attached to a machine",
						Fields: []diagnostic.Field{{Label: "volume", Value: attachment.Name}, {Label: "existing machine", Value: other.Name}},
						Hint:   "destroy the existing machine before attaching the volume", Cause: ErrVolumeInUse,
					}
				}
			}
		}
	}
	for _, current := range existing {
		if current.ID == excludeID {
			continue
		}
		if current.Name == machine.Name {
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "machine name is already in use",
				Fields: []diagnostic.Field{
					{Label: "requested name", Value: machine.Name},
					{Label: "existing machine", Value: fmt.Sprintf("%s (%s)", current.Name, shortReference(current.ID))},
				},
				Hint: "choose a different machine name", Cause: ErrNameExists,
			}
		}
		if machine.VsockCID != 0 && current.VsockCID == machine.VsockCID {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "vsock CID is already in use", Fields: []diagnostic.Field{{Label: "requested CID", Value: strconv.FormatUint(uint64(machine.VsockCID), 10)}, {Label: "existing machine", Value: current.Name}}, Cause: ErrCIDExists}
		}
		for _, nic := range machine.NICs {
			for _, currentNIC := range current.NICs {
				if nic.MAC != "" && currentNIC.NetworkName == nic.NetworkName && currentNIC.MAC == nic.MAC {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "MAC address is already in use on the network", Fields: []diagnostic.Field{{Label: "network", Value: nic.NetworkName}, {Label: "MAC address", Value: nic.MAC}, {Label: "existing machine", Value: current.Name}}, Cause: ErrMACExists}
				}
			}
		}
	}
	return nil
}
