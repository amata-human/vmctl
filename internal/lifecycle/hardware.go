// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

var ErrMachineHardwareChanged = errors.New("machine hardware changed during operation")

type StackMachineHardware struct {
	Devices []domain.DeviceAttachment
	Volumes []domain.VolumeAttachment
	NICs    []domain.MachineNIC
}

// UpdateStackHardware changes attachment membership without replacing the
// machine or its durable PCI map. The next launch frees missing identities and
// fills the first available positions for additions.
func (s MachineService) UpdateStackHardware(ctx context.Context, target, stack string, expected, desired StackMachineHardware) (domain.Machine, error) {
	if s.store == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine hardware update service is unavailable"}
	}
	return withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Machine, error) {
		return s.store.Update(ctx, id, func(machine *domain.Machine) error {
			conflict := func(change string, fields ...diagnostic.Field) error {
				context := []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected stack", Value: stack}, {Label: "saved stack", Value: machine.Stack}, {Label: "current state", Value: string(machine.State)}, {Label: "change", Value: change}}
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack machine hardware changed during reconciliation", Fields: append(context, fields...), Hint: "stop the guest and retry 'vm stack up'", Cause: ErrMachineHardwareChanged}
			}
			if stack == "" || machine.Stack != stack {
				return conflict("machine ownership changed")
			}
			if machine.State != domain.MachineStopped || machine.Runtime != nil {
				return conflict("guest is active or runtime cleanup is pending")
			}
			if !slices.Equal(machine.NICs, expected.NICs) {
				return conflict("network attachments changed")
			}
			if !reflect.DeepEqual(machine.Devices, expected.Devices) {
				return conflict("native device attachments changed")
			}
			if !reflect.DeepEqual(machine.Volumes, expected.Volumes) {
				return conflict("volume attachments changed", diagnostic.Field{Label: "expected volume IDs", Value: hardwareVolumeIDs(expected.Volumes)}, diagnostic.Field{Label: "saved volume IDs", Value: hardwareVolumeIDs(machine.Volumes)})
			}
			if err := validatePlannedStackNICs(*machine, desired.NICs); err != nil {
				return err
			}
			if err := ValidateStackHardware(*machine, desired); err != nil {
				return err
			}
			machine.Devices = slices.Clone(desired.Devices)
			machine.NICs = append([]domain.MachineNIC(nil), desired.NICs...)
			machine.Volumes = slices.Clone(desired.Volumes)
			for _, volume := range expected.Volumes {
				if volume.Type == domain.VolumeTypeMedia {
					machine.Volumes = append(machine.Volumes, volume)
				}
			}
			return nil
		})
	})
}

func hardwareVolumeIDs(volumes []domain.VolumeAttachment) string {
	ids := make([]string, 0, len(volumes))
	for _, volume := range volumes {
		ids = append(ids, volume.VolumeID)
	}
	return strings.Join(ids, ", ")
}

// ValidateStackHardware checks desired membership against the durable PCI map
// before stopping a guest or changing its saved attachments. Launch-only devices
// keep their saved identities; stack-owned endpoints use the desired membership.
func ValidateStackHardware(machine domain.Machine, desired StackMachineHardware) error {
	previous := machine.Hardware
	if machine.Runtime != nil && machine.Runtime.Hardware != nil {
		previous = machine.Runtime.Hardware
	}
	if previous == nil {
		return nil
	}
	var inventory []pciplan.Device
	for _, saved := range previous.Devices {
		if strings.HasPrefix(saved.ID, "native-usb-controller-") || strings.HasPrefix(saved.ID, "device:") || strings.HasPrefix(saved.ID, "volume:") || strings.HasPrefix(saved.ID, "nic:") || strings.HasPrefix(saved.ID, "nic-slot:") {
			continue
		}
		inventory = append(inventory, pciplan.Device{ID: saved.ID, VFs: saved.VFCount})
	}
	usbPorts := 0
	for _, attached := range desired.Devices {
		port := attached.Descriptor.Ports[attached.Port]
		if port.UsesUSB(attached.Parameters) {
			if usbPorts%pciplan.USBPortsPerController == 0 {
				inventory = append(inventory, pciplan.Device{ID: pciplan.NativeUSBController(usbPorts)})
			}
			usbPorts++
			continue
		}
		if port.Chip || port.I2C != nil {
			continue
		}
		vfs := 0
		if port.SRIOV != nil {
			vfs = int(port.SRIOV.TotalVFs)
		}
		inventory = append(inventory, pciplan.Device{ID: "device:" + attached.Name, Requested: attached.PCIAddress, VFs: vfs})
	}
	for _, attached := range desired.Volumes {
		inventory = append(inventory, pciplan.Device{ID: "volume:" + attached.VolumeID})
	}
	for _, attached := range machine.Volumes {
		if attached.Type == domain.VolumeTypeMedia {
			inventory = append(inventory, pciplan.Device{ID: "volume:" + attached.VolumeID})
		}
	}
	for _, nic := range desired.NICs {
		if nic.NativeDevice != "" {
			continue
		}
		id := "nic:" + nic.AttachmentID
		if nic.AttachmentID == "" {
			id = fmt.Sprintf("nic-slot:%d", nic.Slot)
		}
		inventory = append(inventory, pciplan.Device{ID: id})
	}
	_, err := pciplan.PlanForPlatform(machine.Name, inventory, previous, previous.Platform)
	return err
}
