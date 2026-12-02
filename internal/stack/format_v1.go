// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/stackschema"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
	"gopkg.in/yaml.v3"
)

// DeviceDefinition keeps the declarative device definition separate from its
// eventual owner or backend. Inline definitions are never converted into root
// resources merely to fit the legacy execution model.
type DeviceDefinition struct {
	Config DeviceConfig
	Ports  map[string]string
}

var v1LocalName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// isV1Document is only dispatch, never validation. In particular an unquoted
// version 1.0 is dispatched here so the schema loader can diagnose its type.
func isV1Document(data []byte) (bool, error) {
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return false, err
	}
	if len(node.Content) == 0 || node.Content[0].Kind != yaml.MappingNode {
		return false, nil
	}
	root := node.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "version" && root.Content[i+1].Value == FormatVersionV1 {
			return true, nil
		}
	}
	return false, nil
}

func decodeV1(source string, data []byte) (Config, error) {
	document, err := stackschema.Parse(source, data)
	if err != nil {
		return Config{}, err
	}
	c := Config{
		Version: FormatVersionV1, Source: source, SourceDigest: ManifestDigest(data),
		v1Document: document, Networks: map[string]NetworkConfig{}, Volumes: map[string]VolumeConfig{},
		Devices: map[string]DeviceConfig{}, DeviceDefinitions: map[string]DeviceDefinition{}, VMs: map[string]VMConfig{},
	}
	root := document.Value
	c.Name, _ = root["name"].(string)
	if c.Name == "" {
		c.Name = filepath.Base(filepath.Dir(source))
		if !v1LocalName.MatchString(c.Name) {
			return Config{}, document.Diagnostic("/name", "directory-derived stack name is invalid; set an explicit name using letters, digits, underscores, hyphens, and dots", nil)
		}
		root["name"] = c.Name
	}
	base := filepath.Dir(source)
	for _, name := range SortedKeys(v1Map(root["networks"])) {
		wire := v1Object(v1Map(root["networks"])[name])
		if bind, exists := wire["bind"]; exists {
			wire["link"] = v1Object(bind)
			delete(wire, "bind")
		}
		if options, exists := wire["options"]; exists {
			wire["options"] = v1Object(options)
		}
		var network NetworkConfig
		if err := v1Decode(wire, &network); err != nil {
			return Config{}, document.Diagnostic(v1Path("networks", name), "network settings cannot be decoded", err)
		}
		if !network.External {
			network.MTU = 1500
		}
		c.Networks[name] = network
	}
	for _, name := range SortedKeys(v1Map(root["volumes"])) {
		var volume VolumeConfig
		if err := v1Decode(v1Object(v1Map(root["volumes"])[name]), &volume); err != nil {
			return Config{}, document.Diagnostic(v1Path("volumes", name), "volume settings cannot be decoded", err)
		}
		volume.SizeBytes, err = vmvolume.ParseSize(volume.Size)
		if err != nil {
			return Config{}, document.Diagnostic(v1Path("volumes", name, "size"), "volume size is outside the supported range", err)
		}
		c.Volumes[name] = volume
	}
	for _, name := range SortedKeys(v1Map(root["devices"])) {
		definition, err := decodeV1Device(v1Map(v1Map(root["devices"])[name]), base)
		if err != nil {
			return Config{}, document.Diagnostic(v1Path("devices", name), "device settings cannot be decoded", err)
		}
		c.Devices[name], c.DeviceDefinitions[name] = definition.Config, definition
	}
	for _, name := range SortedKeys(v1Map(root["machines"])) {
		vm, err := c.decodeV1Machine(name, v1Map(v1Map(root["machines"])[name]), base)
		if err != nil {
			return Config{}, err
		}
		c.VMs[name] = vm
	}
	if err := c.validateV1(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c Config) decodeV1Machine(name string, original map[string]any, base string) (VMConfig, error) {
	wire := v1Object(original)
	if build, exists := wire["build"]; exists {
		buildMap := v1Object(build)
		buildMap["path"] = buildMap["context"]
		delete(buildMap, "context")
		image := map[string]any{"build": buildMap}
		if tag, exists := wire["image"]; exists {
			image["tag"] = tag
		}
		wire["image"] = image
		delete(wire, "build")
	}
	for _, field := range []string{"smbios", "netboot", "tpm"} {
		if value, exists := wire[field]; exists {
			wire[field] = v1Object(value)
		}
	}
	if firmware, ok := wire["firmware"].(map[string]any); ok {
		wire["firmware"] = v1Object(firmware)
	}
	for old, renamed := range map[string]string{"enable_host_egress": "allow_egress", "power_control_target": "power_target"} {
		if value, exists := wire[old]; exists {
			wire[renamed] = value
			delete(wire, old)
		}
	}
	for _, field := range []string{"nics", "volumes"} {
		if value, exists := wire[field]; exists {
			entries := make([]any, 0, len(v1Map(value)))
			for _, key := range SortedKeys(v1Map(value)) {
				entries = append(entries, v1Object(v1Map(value)[key]))
			}
			wire[field] = entries
		}
	}
	if values, exists := wire["environment"]; exists {
		env := map[string]any{}
		for key, value := range v1Map(values) {
			if literal, ok := value.(string); ok {
				env[key] = map[string]any{"value": literal}
			} else {
				env[key] = map[string]any{"valueFrom": v1Object(v1Map(value)["value_from"])}
			}
		}
		wire["env"] = env
		delete(wire, "environment")
	}
	if dependencies, exists := wire["depends_on"]; exists {
		wire["depends_on"] = SortedKeys(v1Map(dependencies))
	}
	if values, exists := wire["ports"]; exists {
		publications := make([]any, 0)
		for i, value := range values.([]any) {
			publication := v1Map(value)
			hostPort, err := strconv.Atoi(publication["published"].(string))
			if err != nil {
				return VMConfig{}, c.v1Problem(v1Path("machines", name, "ports", strconv.Itoa(i), "published"), "published port is outside the supported range", err)
			}
			publications = append(publications, map[string]any{"host_port": hostPort, "guest_port": publication["target"], "protocol": "tcp"})
		}
		wire["publish"] = publications
		delete(wire, "ports")
	}
	inline := map[string]DeviceDefinition{}
	if values, exists := wire["devices"]; exists {
		bindings := map[string]any{}
		for _, binding := range SortedKeys(v1Map(values)) {
			attachment := v1Object(v1Map(values)[binding])
			if device, exists := attachment["device"]; exists {
				definition, err := decodeV1Device(v1Map(device), base)
				if err != nil {
					return VMConfig{}, c.v1Problem(v1Path("machines", name, "devices", binding, "device"), "inline device settings cannot be decoded", err)
				}
				inline[binding] = definition
				delete(attachment, "device")
			}
			bindings[binding] = attachment
		}
		wire["devices"] = bindings
	}
	if value, exists := wire["probes"]; exists {
		probes := v1Object(value)
		for _, slot := range []string{"readiness", "health"} {
			if _, ok := probes[slot].(map[string]any); ok {
				probes[slot] = v1Object(probes[slot])
				for _, field := range []string{"timeout", "interval"} {
					if raw, exists := v1Map(probes[slot])[field]; exists {
						duration, err := time.ParseDuration(raw.(string))
						if err != nil {
							return VMConfig{}, c.v1Problem(v1Path("machines", name, "probes", slot, field), "probe duration is outside the supported range", err)
						}
						if duration < 0 || duration > 10*time.Minute {
							return VMConfig{}, c.v1Problem(v1Path("machines", name, "probes", slot, field), "probe duration must be between zero and 10m; zero selects the default", nil)
						}
					}
				}
			}
		}
		wire["probes"] = probes
	}
	var probes *ProbeConfig
	if value, exists := wire["probes"]; exists {
		probes = &ProbeConfig{}
		if err := v1Decode(value, probes); err != nil {
			return VMConfig{}, c.v1ProbeProblem(v1Path("machines", name, "probes"), v1Map(value), err)
		}
		delete(wire, "probes")
	}
	var vm VMConfig
	// The format 1.0 schema still owns this frontend limit. Do not expose it
	// through the legacy decoder, where capacity now follows persisted PCI.
	maxNICSlots := 8
	if value, exists := wire["max_nic_slots"]; exists {
		if err := v1Decode(value, &maxNICSlots); err != nil {
			return VMConfig{}, c.v1Problem(v1Path("machines", name, "max_nic_slots"), "NIC capacity cannot be decoded", err)
		}
		delete(wire, "max_nic_slots")
	}
	if err := v1Decode(wire, &vm); err != nil {
		return VMConfig{}, c.v1Problem(v1Path("machines", name), "machine settings cannot be decoded", err)
	}
	vm.InlineDevices = inline
	vm.Probes = probes
	vm.MaxNICSlots = &maxNICSlots
	if _, explicit := original["nics"]; !explicit {
		vm.NICs = []NICConfig{{Network: "default"}}
	} else {
		for index, key := range SortedKeys(v1Map(original["nics"])) {
			vm.NICs[index].Name = key
		}
	}
	for index, key := range SortedKeys(v1Map(original["volumes"])) {
		vm.Volumes[index].Name = key
	}
	if vm.ImageBuild != nil {
		if err := validateImageBuildPath(c.Name, name, vm.ImageBuild.Path); err != nil {
			return VMConfig{}, c.v1Problem(v1Path("machines", name, "build", "context"), "image build context is invalid", err)
		}
		vm.ImageBuild.Path = resolvePath(base, vm.ImageBuild.Path)
		if vm.Image == "" {
			vm.Image = c.Name + "/" + name
			vm.imageInferred = true
		}
	}
	if vm.HasExplicitImageReference() {
		reference, registry, err := RegistryImageReference(vm.Image, vm.ImageBuild != nil)
		if err != nil {
			return VMConfig{}, c.v1Problem(v1Path("machines", name, "image"), "machine image reference is invalid", err)
		}
		if registry {
			vm.Image = reference.Name()
			original["image"] = vm.Image
		}
	}
	if vm.Firmware != "" {
		if strings.ContainsRune(vm.Firmware, '\x00') {
			return VMConfig{}, c.v1Problem(v1Path("machines", name, "firmware"), "firmware path must not contain NUL", nil)
		}
		vm.Firmware = resolvePath(base, vm.Firmware)
	}
	if vm.Board != nil {
		defaults := vm.WithBoardDefaults()
		if vm.Arch == "" {
			vm.Arch = defaults.Arch
		}
		if vm.Accelerator == "" {
			vm.Accelerator = "tcg"
		}
	}
	if vm.Arch == "" {
		vm.Arch = "host"
	}
	arch, err := architecture.Selection(vm.Arch)
	if err != nil {
		return VMConfig{}, c.v1Problem(v1Path("machines", name, "arch"), "guest architecture is invalid", err)
	}
	vm.Arch = arch
	if _, exists := original["arch"]; exists {
		original["arch"] = arch
	}
	selected, err := acceleration.Parse(vm.Accelerator)
	if err != nil {
		return VMConfig{}, c.v1Problem(v1Path("machines", name, "accelerator"), "accelerator is invalid", err)
	}
	vm.Accelerator = string(selected)
	if vm.WaitReady && vm.ReadyTimeout == "" {
		vm.ReadyTimeout = "30m"
	}
	for index := range vm.NICs {
		nic := &vm.NICs[index]
		path := v1Path("machines", name, "nics", nic.Name)
		if nic.IP != "" {
			prefix, err := netip.ParsePrefix(nic.IP)
			if err != nil {
				return VMConfig{}, c.v1Problem(path+"/ip", "NIC IP must be an address with a CIDR prefix", err)
			}
			nic.IP = prefix.String()
			v1Map(v1Map(original["nics"])[nic.Name])["ip"] = nic.IP
		}
		if nic.MAC != "" {
			mac, err := net.ParseMAC(nic.MAC)
			if err != nil {
				return VMConfig{}, c.v1Problem(path+"/mac", "NIC MAC must be a six-byte unicast address", err)
			}
			if len(mac) != 6 || mac[0]&1 != 0 {
				return VMConfig{}, c.v1Problem(path+"/mac", "NIC MAC must be a six-byte unicast address", nil)
			}
			nic.MAC = mac.String()
			v1Map(v1Map(original["nics"])[nic.Name])["mac"] = nic.MAC
		}
	}
	for binding, attachment := range vm.Devices {
		sort.Strings(attachment.Lifecycle)
		vm.Devices[binding] = attachment
	}
	return vm, nil
}

func decodeV1Device(value map[string]any, base string) (DeviceDefinition, error) {
	wire := v1Object(value)
	delete(wire, "ports")
	var config DeviceConfig
	if err := v1Decode(wire, &config); err != nil {
		return DeviceDefinition{}, err
	}
	if config.Build != "" {
		if strings.ContainsRune(config.Build, '\x00') {
			return DeviceDefinition{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device build path must not contain NUL"}
		}
		config.Build = resolvePath(base, config.Build)
	}
	result := DeviceDefinition{Config: config, Ports: map[string]string{}}
	for key, connection := range v1Map(value["ports"]) {
		result.Ports[key], _ = v1Map(connection)["network"].(string)
	}
	return result, nil
}

func v1Map(value any) map[string]any {
	if mapping, ok := value.(map[string]any); ok {
		return mapping
	}
	return nil
}

// v1Object removes only this configuration object's metadata. It must never
// recurse into arbitrary user-named maps, where x-metadata can be a real name.
func v1Object(value any) map[string]any {
	result := map[string]any{}
	for key, child := range v1Map(value) {
		if key != "x-metadata" {
			result[key] = child
		}
	}
	return result
}

func v1Decode(value any, target any) error {
	data, err := stackschema.MarshalValue(value)
	if err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	return decoder.Decode(target)
}

func v1Path(parts ...string) string {
	var path strings.Builder
	for _, part := range parts {
		path.WriteByte('/')
		path.WriteString(strings.ReplaceAll(strings.ReplaceAll(part, "~", "~0"), "/", "~1"))
	}
	return path.String()
}

func (c Config) v1Problem(pointer, summary string, cause error) error {
	if c.v1Document != nil {
		return c.v1Document.Diagnostic(pointer, summary, cause)
	}
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary,
		Fields: []diagnostic.Field{{Label: "source", Value: c.Source}, {Label: "field", Value: pointer}}, Cause: cause, CauseSensitive: true}
}

// Structural validation has already checked provider fields. Diagnose the
// remaining cloud-init constraints without exposing marker contents, while
// retaining the existing probe validator's cause for programmatic inspection.
func (c Config) v1ProbeProblem(pointer string, probes map[string]any, cause error) error {
	for _, slot := range []string{"readiness", "health"} {
		provider := v1Map(probes[slot])
		if provider["provider"] != "cloud-init" {
			continue
		}
		success, _ := provider["success_marker"].(string)
		failure, _ := provider["failure_marker"].(string)
		if success == failure {
			return c.v1Problem(pointer+"/"+slot+"/failure_marker", "failure marker must differ from success_marker", cause)
		}
		for _, field := range []string{"success_marker", "failure_marker"} {
			marker, _ := provider[field].(string)
			if len(marker) > 256 {
				return c.v1Problem(pointer+"/"+slot+"/"+field, fmt.Sprintf("marker is %d UTF-8 bytes; maximum is 256 bytes", len(marker)), cause)
			}
		}
	}
	return c.v1Problem(pointer, "probe overrides are invalid", cause)
}

// These validators expose only configuration names, addresses, and limits in
// their structured fields. Keep those safe details visible instead of hiding
// the failed condition with the wrapped cause.
func (c Config) v1SafeProblem(pointer string, cause error) error {
	var detail *diagnostic.Error
	if !errors.As(cause, &detail) {
		return c.v1Problem(pointer, "configuration is invalid", cause)
	}
	problem := detail.Summary
	for _, field := range detail.Fields {
		if field.Label == "variable" {
			pointer += v1Path(field.Value)
		}
		if field.Value != "" {
			problem += "; " + field.Label + ": " + field.Value
		}
	}
	return c.v1Problem(pointer, problem, cause)
}

func (c Config) validateV1PCI(machine string, addresses, pointers []string) error {
	// Keep the approved format 1.0 semantic rules separate from runtime
	// allocation. The common planner permits newer layouts that this schema
	// does not yet expose, and package-dependent allocation remains deferred.
	seen := map[string]int{}
	parsed := make([]pciplan.Address, len(addresses))
	for index, address := range addresses {
		value, err := pciplan.Parse(address)
		if err != nil {
			return c.v1SafeProblem(pointers[index], err)
		}
		parsed[index] = value
		if previous, exists := seen[address]; exists {
			cause := pciplan.Collision(machine, value, pointers[index], pointers[previous])
			return c.v1Problem(pointers[index], fmt.Sprintf("PCI address %s is already assigned at %s", address, pointers[previous]), cause)
		}
		seen[address] = index
	}
	for index, address := range parsed {
		zero := address
		zero.Function = 0
		if _, exists := seen[zero.String()]; !exists {
			cause := &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native PCI function zero is missing",
				Fields: []diagnostic.Field{{Label: "PCI address", Value: zero.String()}}}
			return c.v1Problem(pointers[index], fmt.Sprintf("PCI address %s requires function zero %s on the same bus", address.String(), zero.String()), cause)
		}
	}
	return nil
}

func marshalV1(c Config) ([]byte, error) {
	if c.v1Document == nil {
		return nil, c.v1Problem("", "format 1.0 output requires its original declaration", nil)
	}
	if err := c.validateV1(); err != nil {
		return nil, err
	}
	data, err := c.v1Document.YAML()
	if err != nil {
		return nil, c.v1Problem("", "cannot render normalized stack configuration", err)
	}
	return data, nil
}

func (c Config) validateV1() error {
	if c.v1Document == nil {
		return c.v1Problem("", "format 1.0 validation requires a schema-validated declaration", nil)
	}
	links, volumes, ports, controllers, devicePorts := map[string]string{}, map[string]string{}, map[int]string{}, map[string]string{}, map[string]string{}
	builds := map[string]ImageBuildDefinition{}
	buildOwners := map[string]string{}
	for _, name := range SortedKeys(c.Networks) {
		if binding := c.Networks[name].Link; binding != nil {
			if previous, exists := links[binding.Interface]; exists {
				return c.v1Problem(v1Path("networks", name, "bind", "interface"), fmt.Sprintf("host interface is already bound by network %q", previous), nil)
			}
			links[binding.Interface] = name
		}
	}
	for _, name := range SortedKeys(c.DeviceDefinitions) {
		if err := c.validateV1Device(c.DeviceDefinitions[name], v1Path("devices", name)); err != nil {
			return err
		}
	}
	for _, name := range SortedKeys(c.VMs) {
		vm := c.VMs[name]
		path := v1Path("machines", name)
		if err := vm.validateBoard(); err != nil {
			return c.v1Problem(path+"/board", err.Error(), nil)
		}
		if vm.HasExplicitImageReference() {
			if _, _, err := RegistryImageReference(vm.Image, vm.ImageBuild != nil); err != nil {
				return c.v1Problem(path+"/image", "machine image reference is invalid", err)
			}
		}
		if vm.ImageBuild != nil {
			definition := ImageBuildDefinition{Tag: vm.Image, Path: vm.ImageBuild.Path, Arguments: vm.ImageBuild.Args}
			if previous, exists := builds[vm.Image]; exists && !sameImageBuild(previous, definition) {
				return c.v1Problem(path+"/build", fmt.Sprintf("image build conflicts with machine %q", buildOwners[vm.Image]), nil)
			}
			builds[vm.Image], buildOwners[vm.Image] = definition, name
		}
		if vm.FirmwareImage != nil {
			if _, err := ociregistry.ParseReference(vm.FirmwareImage.Image, false); err != nil {
				return c.v1Problem(path+"/firmware/image", "firmware image reference is invalid", err)
			}
		}
		if vm.MaxNICSlots != nil && len(vm.NICs) > *vm.MaxNICSlots {
			return c.v1Problem(path+"/max_nic_slots", fmt.Sprintf("NIC capacity %d is less than the %d declared NICs", *vm.MaxNICSlots, len(vm.NICs)), nil)
		}
		if err := validateMemoryMerge(vm); err != nil {
			return c.v1Problem(path+"/memory_merge", "memory merging is configured twice", err)
		}
		macs := map[string]string{}
		for _, nic := range vm.NICs {
			if nic.Name != "" {
				if _, exists := c.Networks[nic.Network]; !exists {
					return c.v1Problem(path+"/nics/"+nic.Name+"/network", fmt.Sprintf("network %q is not declared", nic.Network), nil)
				}
			}
			if nic.MAC != "" {
				if previous, exists := macs[nic.MAC]; exists {
					return c.v1Problem(path+"/nics/"+nic.Name+"/mac", fmt.Sprintf("MAC address is already used by attachment %q", previous), nil)
				}
				macs[nic.MAC] = nic.Name
			}
		}
		for _, attachment := range vm.Volumes {
			pointer := path + "/volumes/" + attachment.Name + "/source"
			if _, exists := c.Volumes[attachment.Source]; !exists {
				return c.v1Problem(pointer, fmt.Sprintf("volume %q is not declared", attachment.Source), nil)
			}
			if previous, exists := volumes[attachment.Source]; exists {
				return c.v1Problem(pointer, fmt.Sprintf("volume is already attached at %s", previous), nil)
			}
			volumes[attachment.Source] = pointer
		}
		var addresses, addressPointers []string
		for _, binding := range SortedKeys(vm.Devices) {
			attachment := vm.Devices[binding]
			pointer := path + "/devices/" + binding
			definition, inline := vm.InlineDevices[binding]
			if inline {
				if err := c.validateV1Device(definition, pointer+"/device"); err != nil {
					return err
				}
			} else {
				var exists bool
				definition, exists = c.DeviceDefinitions[attachment.Source]
				if !exists {
					return c.v1Problem(pointer+"/source", fmt.Sprintf("device %q is not declared", attachment.Source), nil)
				}
				key := attachment.Source + "/" + attachment.Port
				if previous, exists := devicePorts[key]; exists {
					return c.v1Problem(pointer+"/port", fmt.Sprintf("device endpoint is already bound at %s", previous), nil)
				}
				devicePorts[key] = pointer
			}
			if attachment.Network != "" {
				if _, exists := c.Networks[attachment.Network]; !exists {
					return c.v1Problem(pointer+"/network", fmt.Sprintf("network %q is not declared", attachment.Network), nil)
				}
				if _, exists := definition.Ports[attachment.Port]; exists {
					return c.v1Problem(pointer+"/network", "device endpoint already has network wiring in its definition", nil)
				}
			}
			// Endpoint kind and automatic capacity require a package descriptor.
			// Pure validation can only check explicitly requested PCI addresses.
			if attachment.PCIAddress != "" {
				addresses = append(addresses, attachment.PCIAddress)
				addressPointers = append(addressPointers, pointer+"/pci_address")
			}
		}
		if err := c.validateV1PCI(name, addresses, addressPointers); err != nil {
			return err
		}
		for i, publication := range vm.Publish {
			if previous, exists := ports[publication.HostPort]; exists {
				return c.v1Problem(path+"/ports/"+strconv.Itoa(i)+"/published", fmt.Sprintf("host port %d is already published by machine %q", publication.HostPort, previous), nil)
			}
			ports[publication.HostPort] = name
		}
		if vm.ReadyTimeout != "" {
			duration, err := time.ParseDuration(vm.ReadyTimeout)
			if err != nil {
				return c.v1Problem(path+"/ready_timeout", "readiness timeout is outside the supported duration range", err)
			}
			if duration <= 0 {
				return c.v1Problem(path+"/ready_timeout", "readiness timeout must be greater than zero", nil)
			}
		}
		if _, err := vm.ResolveEnv(func(string) (string, bool) { return "", true }); err != nil {
			return c.v1SafeProblem(path+"/environment", err)
		}
		for _, dependency := range vm.DependsOn {
			if dependency == name {
				return c.v1Problem(path+"/depends_on/"+dependency, "machine cannot depend on itself", nil)
			}
			if _, exists := c.VMs[dependency]; !exists {
				return c.v1Problem(path+"/depends_on/"+dependency, fmt.Sprintf("machine %q is not declared", dependency), nil)
			}
		}
		if vm.PowerTarget != "" {
			if vm.PowerTarget == name {
				return c.v1Problem(path+"/power_control_target", "machine cannot power-control itself", nil)
			}
			if _, exists := c.VMs[vm.PowerTarget]; !exists {
				return c.v1Problem(path+"/power_control_target", fmt.Sprintf("machine %q is not declared", vm.PowerTarget), nil)
			}
			if previous, exists := controllers[vm.PowerTarget]; exists {
				return c.v1Problem(path+"/power_control_target", fmt.Sprintf("target is already power-controlled by machine %q", previous), nil)
			}
			controllers[vm.PowerTarget] = name
		}
	}
	if _, err := c.VMOrder(); err != nil {
		return c.v1Problem("/machines", "machine dependencies contain a cycle", err)
	}
	return nil
}

func (c Config) validateV1Device(definition DeviceDefinition, pointer string) error {
	if definition.Config.Image != "" {
		if _, err := ociregistry.ParseReference(definition.Config.Image, false); err != nil {
			return c.v1Problem(pointer+"/image", "device image reference is invalid", err)
		}
	}
	for _, port := range SortedKeys(definition.Ports) {
		network := definition.Ports[port]
		if _, exists := c.Networks[network]; !exists {
			return c.v1Problem(pointer+"/ports/"+port+"/network", fmt.Sprintf("network %q is not declared", network), nil)
		}
	}
	return nil
}
