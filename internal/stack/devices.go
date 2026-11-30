// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"gopkg.in/yaml.v3"
)

type DeviceConfig struct {
	Parameters map[string]string `yaml:"parameters,omitempty"`
	Build      string            `yaml:"build,omitempty"`
	Image      string            `yaml:"image,omitempty"`
}
type VMDeviceConfig struct {
	Network    string   `yaml:"network,omitempty"`
	PCIAddress string   `yaml:"pci_address,omitempty"`
	Lifecycle  []string `yaml:"lifecycle,omitempty"`
	Source     string   `yaml:"source"`
	Port       string   `yaml:"port"`
}

func (c Config) validateDevices() error {
	if len(c.Devices) != 0 && c.Version != FormatVersionV5 && c.Version != FormatVersionV6 && c.Version != FormatVersionV7 {
		return fmt.Errorf("devices require stack format 0.5")
	}
	for _, name := range SortedKeys(c.Devices) {
		configured := c.Devices[name]
		if !device.ValidName(name) {
			return fmt.Errorf("device %q requires a valid local name", name)
		}
		if (configured.Build == "") == (configured.Image == "") || (strings.TrimSpace(configured.Build) == "" && strings.TrimSpace(configured.Image) == "") {
			return fmt.Errorf("device %q requires exactly one of build or image", name)
		}
		if configured.Image != "" {
			if _, err := ociregistry.ParseReference(configured.Image, false); err != nil {
				return fmt.Errorf("device %q image: %w", name, err)
			}
			continue
		}
		// The interface comes from the built package; ports are checked during planning.
		if info, err := os.Stat(configured.Build); err != nil || !info.IsDir() {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device build source is not a directory",
				Fields: []diagnostic.Field{{Label: "device", Value: name}, {Label: "expected path", Value: configured.Build}},
				Hint:   "set build to the device's Go main package directory, relative to the stack file", Cause: err}
		}
	}
	owners := make(map[string]string)
	for _, name := range SortedKeys(c.VMs) {
		vm := c.VMs[name]
		if len(vm.Devices) != 0 && c.Version != FormatVersionV5 && c.Version != FormatVersionV6 && c.Version != FormatVersionV7 {
			return fmt.Errorf("VM %q devices require stack format 0.5", name)
		}
		addresses := map[pciplan.Address]string{}
		byBinding := map[string]pciplan.Address{}
		for _, binding := range SortedKeys(vm.Devices) {
			if address := vm.Devices[binding].PCIAddress; address != "" {
				parsed, err := pciplan.Parse(address)
				if err != nil {
					return fmt.Errorf("VM %q attachment %q: %w", name, binding, err)
				}
				if owner, ok := addresses[parsed]; ok {
					return pciplan.Collision(name, parsed, binding, owner)
				}
				addresses[parsed] = binding
				byBinding[binding] = parsed
			}
		}
		for _, binding := range SortedKeys(byBinding) {
			address := byBinding[binding]
			if address.Function != 0 {
				zero := address
				zero.Function = 0
				if _, ok := addresses[zero]; !ok {
					return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "PCI function zero is missing", Fields: []diagnostic.Field{{Label: "machine", Value: name}, {Label: "device", Value: binding}, {Label: "expected PCI address", Value: zero.String()}}, Hint: "assign function zero before using other functions of the same slot"}
				}
			}
		}
		for _, binding := range SortedKeys(vm.Devices) {
			attachment := vm.Devices[binding]
			if attachment.Network != "" {
				if _, ok := c.Networks[attachment.Network]; !ok {
					return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device uplink references an unknown network", Fields: []diagnostic.Field{{Label: "VM", Value: name}, {Label: "attachment", Value: binding}, {Label: "network", Value: attachment.Network}}}
				}
			}
			seenGrants := make(map[string]bool)
			for _, grant := range attachment.Lifecycle {
				if (grant != "observe" && grant != "ensure_on") || seenGrants[grant] {
					return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device lifecycle grants must be unique observe or ensure_on values", Fields: []diagnostic.Field{{Label: "VM", Value: name}, {Label: "attachment", Value: binding}}}
				}
				seenGrants[grant] = true
			}
			if !device.ValidName(binding) {
				return fmt.Errorf("VM %q device binding %q is invalid", name, binding)
			}
			if _, ok := c.Devices[attachment.Source]; !ok {
				return fmt.Errorf("VM %q references unknown device %q", name, attachment.Source)
			}
			if !device.ValidName(attachment.Port) {
				return fmt.Errorf("VM %q device %q references unknown port %q", name, attachment.Source, attachment.Port)
			}
			key := attachment.Source + ":" + attachment.Port
			if owner, ok := owners[key]; ok {
				return fmt.Errorf("VM %q and VM %q both bind device port %q", owner, name, key)
			}
			owners[key] = name
		}
	}
	return nil
}

// Reject even empty declarations in old formats: merely recognizing the new
// field would otherwise change their formerly strict schemas.
func validateDeviceFieldVersions(document *yaml.Node, version string) error {
	if version == FormatVersionV5 || version == FormatVersionV6 || version == FormatVersionV7 || document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if key.Value == "devices" {
			return fmt.Errorf("line %d: devices require stack format 0.5", key.Line)
		}
		if key.Value != "vms" || value.Kind != yaml.MappingNode {
			continue
		}
		for j := 1; j < len(value.Content); j += 2 {
			vm := value.Content[j]
			if vm.Kind != yaml.MappingNode {
				continue
			}
			for k := 0; k+1 < len(vm.Content); k += 2 {
				if vm.Content[k].Value == "devices" {
					return fmt.Errorf("line %d: VM devices require stack format 0.5", vm.Content[k].Line)
				}
			}
		}
	}
	return nil
}

// Resource identifies a declaration or VM in the stack's dependency DAG. Native
// devices are realized inside their owning VMs; the device vertex prepares the
// artifact and authorized bindings, and does not start a separate process.
type Resource struct{ Kind, Name string }

func (c Config) ResourceOrder() ([]Resource, error) {
	order, err := c.VMOrder()
	if err != nil {
		return nil, err
	}
	result := make([]Resource, 0, len(c.Devices)+len(order))
	for _, name := range SortedKeys(c.Devices) {
		result = append(result, Resource{Kind: "device", Name: name})
	}
	for _, name := range order {
		result = append(result, Resource{Kind: "vm", Name: name})
	}
	return result, nil
}

func sameDeviceAttachments(left, right []domain.DeviceAttachment) bool {
	if len(left) != len(right) {
		return false
	}
	byName := make(map[string]domain.DeviceAttachment, len(right))
	for _, attachment := range right {
		if _, duplicate := byName[attachment.Name]; duplicate {
			return false
		}
		byName[attachment.Name] = attachment
	}
	for _, a := range left {
		b, exists := byName[a.Name]
		if !exists || !maps.Equal(a.Parameters, b.Parameters) || a.DeviceID != b.DeviceID || a.Port != b.Port || a.PCIAddress != b.PCIAddress || a.Library != b.Library || a.Source != b.Source || !reflect.DeepEqual(a.Descriptor, b.Descriptor) || !sameLifecycleGrants(a.Lifecycle, b.Lifecycle) {
			return false
		}
		delete(byName, a.Name)
	}
	return true
}

// planDeviceUpdates rejects stale snapshots and omitted consumers before any
// restart. In particular, an orphan must not silently keep the old package.
func (s StackService) planDeviceUpdates(ctx context.Context, config Config, targets UpTargets, request UpRequest) (map[string]bool, error) {
	affected := make(map[string]bool)
	if len(request.DeviceUpdates) == 0 {
		return affected, nil
	}
	if err := s.Store.ValidateDeviceImageUpdates(ctx, config.Name, request.DeviceUpdates); err != nil {
		return nil, err
	}
	byID := make(map[string]string)
	for name, target := range targets.machines {
		byID[target.ID] = name
	}
	for _, update := range request.DeviceUpdates {
		for _, port := range update.Expected.Ports {
			if port.MachineID == "" {
				continue
			}
			name, ok := byID[port.MachineID]
			if !ok {
				return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device image update has an undeclared attached machine",
					Fields: []diagnostic.Field{{Label: "device", Value: update.Expected.Name}, {Label: "machine ID", Value: port.MachineID}},
					Hint:   "restore the attached machine to the stack file or remove it before updating the device"}
			}
			if update.Expected.ImageDigest != update.Desired.ImageDigest || update.Expected.Library != update.Desired.Library || !maps.Equal(update.Expected.Parameters, update.Desired.Parameters) {
				affected[name] = true
			}
		}
	}
	return affected, nil
}

func updatedDeviceAttachments(saved []domain.DeviceAttachment, updates []domain.DeviceImageUpdate) []domain.DeviceAttachment {
	result := append([]domain.DeviceAttachment(nil), saved...)
	for i := range result {
		for _, update := range updates {
			if result[i].DeviceID == update.Expected.ID {
				result[i].Parameters = maps.Clone(update.Desired.Parameters)
				result[i].Library = update.Desired.Library
				result[i].Descriptor = update.Desired.Descriptor
			}
		}
	}
	return result
}

func sameLifecycleGrants(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
