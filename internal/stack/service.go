// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
)

var ErrStackChanged = errors.New("stack changed during operation")

type Store interface {
	Dir() string
	Resolve(context.Context, string) (domain.Machine, error)
	ResolveNetwork(context.Context, string) (domain.Network, error)
	List(context.Context) ([]domain.Machine, error)
	ListNetworks(context.Context) ([]domain.Network, error)
	ListVolumes(context.Context) ([]domain.Volume, error)
	ResolveVolume(context.Context, string) (domain.Volume, error)
	ListStackRegistrations(context.Context) ([]domain.StackRegistration, error)
	StackRegistration(context.Context, string) (domain.StackRegistration, error)
	UpsertStackRegistration(context.Context, domain.StackRegistration) error
	RemoveStackRegistration(context.Context, string) error
	ListNetworkLinks(context.Context) ([]domain.NetworkLink, error)
	NetworkLink(context.Context, string) (domain.NetworkLink, error)
	ListNetworkPairs(context.Context) ([]domain.NetworkPair, error)
	ListDevices(context.Context) ([]domain.VirtualDevice, error)
	ValidateDeviceImageUpdates(context.Context, string, []domain.DeviceImageUpdate) error
	UpdateDeviceImages(context.Context, string, []domain.DeviceImageUpdate) error
	ClaimStackOperation(context.Context, string) (func() error, error)
	CheckStackActive(context.Context, string) error
	SetStackDeviceLifecycle(context.Context, string, bool) error
	StackTeardown(context.Context, string) (domain.StackTeardown, error)
	ListStackTeardowns(context.Context) ([]domain.StackTeardown, error)
	BeginStackTeardown(context.Context, domain.StackTeardown) error
	FinishStackTeardown(context.Context, string) error
	AddNetwork(context.Context, domain.Network) error
	CompleteStackNetworkRemoval(context.Context, string, string) error
}

// Runtime is the resource-service adapter composed by StackService. It keeps
// stack orchestration independent from CLI parsing and concrete VM/network
// implementations without imposing one lifecycle interface on every resource.
type Runtime interface {
	CreateNetwork(context.Context, domain.Network) error
	PreflightNetworkLink(context.Context, domain.Network, string, string, string) error
	EnsureNetworkLink(context.Context, domain.Network, string, string, string) (domain.NetworkLink, error)
	RemoveNetworkLink(context.Context, domain.Network, string, DownOptions) error
	CreateMachine(context.Context, ResolvedMachine) (domain.Machine, error)
	ConfigurePowerBinding(context.Context, string, string) error
	AttachMachineNetwork(context.Context, string, string, domain.MachineNIC) (domain.Machine, error)
	UpdateMachineResources(context.Context, string, string, MachineResources, MachineResources) (domain.Machine, error)
	UpdateMachineBootOrder(context.Context, string, string, []string, []string) (domain.Machine, error)
	UpdateMachineNetworks(context.Context, string, string, []domain.MachineNIC, []domain.MachineNIC) (domain.Machine, error)
	StartMachine(context.Context, string, bool, acceleration.Policy) (domain.Machine, error)
	WaitMachineReady(context.Context, string, string) error
	StopMachine(context.Context, string) (domain.Machine, error)
	KillMachine(context.Context, string) (domain.Machine, error)
	DestroyMachine(context.Context, string) (domain.Machine, error)
	DestroyNetwork(context.Context, domain.Network, DownOptions) error
	EnsureVolume(context.Context, domain.Volume) (domain.Volume, error)
	DestroyVolume(context.Context, string) (domain.Volume, error)
	InspectNetworkExports(context.Context, Config) error
}

type StackService struct {
	RemoveDevice func(context.Context, string) error
	Store        Store
	Runtime      Runtime
	NewID        func() (string, error)
	Now          func() time.Time
}

func NewStackService(store Store, runtime Runtime) StackService {
	return StackService{Store: store, Runtime: runtime, NewID: identifier.New, Now: time.Now}
}

type UpTargets struct {
	valid        bool
	stackName    string
	networks     map[string]domain.Network
	networkNew   map[string]bool
	links        map[string]NetworkLinkTarget
	linkChecks   map[string]*domain.NetworkLink
	volumes      map[string]domain.Volume
	volumeNew    map[string]bool
	volumeEnsure map[string]bool
	machines     map[string]MachineTarget
}

type NetworkLinkTarget struct {
	Network   domain.Network
	Interface string
	existing  *domain.NetworkLink
}

type MachineTarget struct {
	ID       string
	existing *domain.Machine
}

func (t UpTargets) Networks() map[string]domain.Network {
	result := make(map[string]domain.Network, len(t.networks))
	for name, network := range t.networks {
		result[name] = network
	}
	return result
}

func (t UpTargets) Machine(name string) (MachineTarget, bool) {
	target, ok := t.machines[name]
	if !ok {
		return MachineTarget{}, false
	}
	target.existing = nil
	return target, true
}

// MachinePlatform returns saved concrete hardware without exposing mutable state.
func (t UpTargets) MachinePlatform(name string) (string, *domain.QEMURuntime) {
	target, ok := t.machines[name]
	if !ok || target.existing == nil {
		return "", nil
	}
	machine := target.existing
	runtime := machine.QEMU
	if runtime == nil && machine.Runtime != nil {
		runtime = machine.Runtime.QEMU
	}
	if runtime == nil {
		return machine.MachineType, nil
	}
	identity := *runtime
	return machine.MachineType, &identity
}

// MachineEnvironment returns the saved environment used to preserve managed
// identity formatting across compatible key migrations.
func (t UpTargets) MachineEnvironment(name string) map[string]string {
	target, ok := t.machines[name]
	if !ok || target.existing == nil {
		return nil
	}
	return maps.Clone(target.existing.Env)
}

func (t UpTargets) Volume(name string) (domain.Volume, bool) {
	volume, ok := t.volumes[name]
	return volume, ok
}

type ResolvedMachine struct {
	Spec         machinespec.ResolvedMachineSpec
	Image        domain.Image
	Accelerator  acceleration.Policy
	WaitReady    bool
	ReadyTimeout string
	Devices      []domain.DeviceAttachment
	Volumes      []domain.VolumeAttachment
}

type MachineResources struct {
	QEMU                *domain.QEMURuntime
	MachineType         string
	CPUs                int
	MemoryMergeDisabled bool
	HugetlbBacked       bool
	TPM                 bool
	MemoryMiB           int
}

type UpRequest struct {
	SSHKeyID          string
	DeviceUpdates     []domain.DeviceImageUpdate
	Config            Config
	Machines          map[string]ResolvedMachine
	RestartAuthorized bool
	ForceRestart      bool
}

// GuestRestartRequiredError is returned only after stack-up has validated all
// machine changes and before it performs a resource mutation.
type GuestRestartRequiredError struct {
	Machines []string
}

func (e *GuestRestartRequiredError) Error() string {
	return "stack changes require guest restart authorization"
}

type DownOptions struct {
	Force           bool
	RemoveOrphans   bool
	RemoveVolumes   bool
	Source          string
	RegisteredStack string
	machineOrder    []string
}

type Result struct {
	ResourceIDs    []string
	OrphanMachines []string
	OrphanNetworks []string
}

func (s StackService) ResolveUp(ctx context.Context, config Config) (UpTargets, error) {
	if err := config.RequireRuntimeSupport("up"); err != nil {
		return UpTargets{}, err
	}
	if s.Store == nil {
		return UpTargets{}, invalidStackOperation("stack store is unavailable")
	}
	if err := s.Store.CheckStackActive(ctx, config.Name); err != nil {
		return UpTargets{}, err
	}
	newID := s.NewID
	if newID == nil {
		newID = identifier.New
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	targets := UpTargets{
		valid: true, stackName: config.Name,
		networks: make(map[string]domain.Network), networkNew: make(map[string]bool),
		links: make(map[string]NetworkLinkTarget), linkChecks: make(map[string]*domain.NetworkLink),
		volumes: make(map[string]domain.Volume), volumeNew: make(map[string]bool), volumeEnsure: make(map[string]bool),
		machines: make(map[string]MachineTarget),
	}
	volumes, err := s.Store.ListVolumes(ctx)
	if err != nil {
		return UpTargets{}, err
	}
	volumesByName := make(map[string]domain.Volume, len(volumes))
	for _, volume := range volumes {
		volumesByName[volume.Name] = volume
	}
	for _, localName := range SortedKeys(config.Volumes) {
		configured := config.Volumes[localName]
		sizeBytes, err := configured.sizeInBytes()
		if err != nil {
			return UpTargets{}, fmt.Errorf("volume %q: %w", localName, err)
		}
		name := VolumeName(config.Name, localName)
		if existing, ok := volumesByName[name]; ok {
			if existing.Stack != config.Name {
				return UpTargets{}, adoptionError("volume", name, existing.Stack, config.Name)
			}
			if existing.SizeBytes != sizeBytes {
				return UpTargets{}, &diagnostic.Error{
					Code: diagnostic.CodeConflict, Summary: "stack volume size changed",
					Fields: []diagnostic.Field{{Label: "volume", Value: name}, {Label: "saved size", Value: fmt.Sprintf("%d bytes", existing.SizeBytes)}, {Label: "requested size", Value: fmt.Sprintf("%d bytes", sizeBytes)}},
					Hint:   "restore the declared size or explicitly remove and recreate the volume",
				}
			}
			if existing.Phase == domain.VolumeDeleting {
				return UpTargets{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack volume deletion is in progress", Fields: []diagnostic.Field{{Label: "volume", Value: name}}, Hint: "finish deleting the volume before retrying stack up"}
			}
			targets.volumes[localName] = existing
			targets.volumeEnsure[localName] = true
			continue
		}
		id, err := newID()
		if err != nil {
			return UpTargets{}, err
		}
		path, err := vmvolume.Path(s.Store.Dir(), id)
		if err != nil {
			return UpTargets{}, err
		}
		targets.volumes[localName] = domain.Volume{
			ID: id, Name: name, Path: path, SizeBytes: sizeBytes, Phase: domain.VolumeCreating,
			Stack: config.Name, CreatedAt: now().UTC(),
		}
		targets.volumeNew[localName] = true
		targets.volumeEnsure[localName] = true
	}
	links, err := s.Store.ListNetworkLinks(ctx)
	if err != nil {
		return UpTargets{}, err
	}
	linksByNetwork := make(map[string]domain.NetworkLink, len(links))
	linksByInterface := make(map[string]domain.NetworkLink, len(links))
	for _, link := range links {
		linksByNetwork[link.NetworkID] = link
		linksByInterface[link.ExternalInterface] = link
	}
	for _, localName := range SortedKeys(config.Networks) {
		configured := config.Networks[localName]
		name := NetworkName(localName, configured)
		existing, err := s.Store.ResolveNetwork(ctx, name)
		if err == nil {
			if !configured.External && existing.Stack != config.Name {
				return UpTargets{}, adoptionError("network", name, existing.Stack, config.Name)
			}
			if !configured.External && existing.MTU != configured.MTU {
				return UpTargets{}, networkChanged(existing, configured.MTU)
			}
			if !configured.External && existing.Options != configured.networkOptions() {
				return UpTargets{}, networkOptionsChanged(existing, configured.networkOptions())
			}
			if !configured.External {
				link, linked := linksByNetwork[existing.ID]
				if err := validateStackNetworkLink(config.Name, existing, configured, link, linked); err != nil {
					return UpTargets{}, err
				}
				if linked {
					copy := link
					targets.linkChecks[existing.ID] = &copy
				} else {
					targets.linkChecks[existing.ID] = nil
				}
				if configured.Link != nil {
					copy := link
					targets.links[existing.Name] = NetworkLinkTarget{Network: existing, Interface: configured.Link.Interface, existing: &copy}
				}
			}
			targets.networks[name] = existing
			continue
		}
		if !errors.Is(err, identifier.ErrNotFound) {
			return UpTargets{}, err
		}
		if configured.External {
			return UpTargets{}, externalNetworkNotFound(config.Name, name)
		}
		id, err := newID()
		if err != nil {
			return UpTargets{}, err
		}
		targets.networks[name] = domain.Network{
			ID: id, Name: name, Bridge: vmnetwork.BridgeNameForID(id), MTU: configured.MTU,
			Options: configured.networkOptions(),
			Stack:   config.Name, CreatedAt: now().UTC(),
		}
		targets.networkNew[name] = true
		targets.linkChecks[id] = nil
		if configured.Link != nil {
			if conflict, exists := linksByInterface[configured.Link.Interface]; exists {
				return UpTargets{}, linkInterfaceInUse(configured.Link.Interface, conflict)
			}
			targets.links[name] = NetworkLinkTarget{Network: targets.networks[name], Interface: configured.Link.Interface}
		}
	}
	for _, machineName := range SortedKeys(config.VMs) {
		for _, nic := range config.VMs[machineName].NICs {
			name := NICNetworkName(nic.Network, config.Networks)
			if _, ok := targets.networks[name]; ok {
				continue
			}
			network, err := s.Store.ResolveNetwork(ctx, name)
			if err != nil {
				if errors.Is(err, identifier.ErrNotFound) {
					if name == "default" {
						id, idErr := newID()
						if idErr != nil {
							return UpTargets{}, idErr
						}
						targets.networks[name] = domain.Network{
							ID: id, Name: name, Bridge: vmnetwork.BridgeNameForID(id), MTU: 1500,
							CreatedAt: now().UTC(),
						}
						targets.networkNew[name] = true
						continue
					}
					return UpTargets{}, referencedNetworkNotFound(config.Name, machineName, name)
				}
				return UpTargets{}, err
			}
			targets.networks[name] = network
		}
	}
	for _, name := range SortedKeys(config.VMs) {
		existing, err := s.Store.Resolve(ctx, name)
		if err == nil {
			if existing.Stack != config.Name {
				return UpTargets{}, adoptionError("machine", name, existing.Stack, config.Name)
			}
			copy := existing
			targets.machines[name] = MachineTarget{ID: existing.ID, existing: &copy}
			continue
		}
		if !errors.Is(err, identifier.ErrNotFound) {
			return UpTargets{}, err
		}
		id, err := newID()
		if err != nil {
			return UpTargets{}, err
		}
		targets.machines[name] = MachineTarget{ID: id}
	}
	return targets, nil
}

func validateStackNetworkLink(stackName string, network domain.Network, configured NetworkConfig, saved domain.NetworkLink, linked bool) error {
	if configured.Link == nil {
		if !linked {
			return nil
		}
		return stackNetworkLinkChanged(network, saved, "the stack no longer declares its saved link")
	}
	if !linked {
		return stackNetworkLinkChanged(network, saved, "the existing stack network has no saved link")
	}
	if saved.OwnerStack != stackName {
		owner := saved.OwnerStack
		if owner == "" {
			owner = "imperative"
		}
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack cannot adopt an existing network link", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "saved owner", Value: owner}, {Label: "requested stack", Value: stackName}}, Hint: "remove the existing link with its owning workflow, then run 'vm stack down' before retrying"}
	}
	if saved.DesiredState != domain.NetworkLinkPresent {
		return stackNetworkLinkChanged(network, saved, "the saved link is being removed")
	}
	if saved.ExternalInterface != configured.Link.Interface || saved.MTU != network.MTU {
		return stackNetworkLinkChanged(network, saved, "the saved link interface or MTU differs from the stack")
	}
	return nil
}

func stackNetworkLinkChanged(network domain.Network, saved domain.NetworkLink, change string) error {
	fields := []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "change", Value: change}}
	if saved.ExternalInterface != "" {
		fields = append(fields, diagnostic.Field{Label: "saved interface", Value: saved.ExternalInterface})
	}
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack network link configuration changed", Fields: fields, Hint: "run 'vm stack down' before changing managed network link intent"}
}

func linkInterfaceInUse(externalInterface string, saved domain.NetworkLink) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack network link interface is already in use", Fields: []diagnostic.Field{{Label: "external interface", Value: externalInterface}, {Label: "saved network ID", Value: saved.NetworkID}}, Hint: "remove the existing managed link before retrying stack up"}
}

func (s StackService) validateNetworkDependencies(ctx context.Context, ownedMachines map[string]domain.Machine, ownedNetworks map[string]domain.Network, allMachines []domain.Machine, stackName string, removeOrphans bool) error {
	pairs, err := s.Store.ListNetworkPairs(ctx)
	if err != nil {
		return err
	}
	for _, network := range ownedNetworks {
		for _, pair := range pairs {
			if pair.LocalNetworkID == network.ID || pairUsesNetwork(pair, network.ID) {
				return networkPairDependency(s.Store.Dir(), network.Name, pair.ID)
			}
		}
		var attached, retainedOrphans []string
		for _, machine := range allMachines {
			if _, removed := ownedMachines[machine.Name]; removed {
				continue
			}
			for _, nic := range machine.NICs {
				if nic.NetworkID == network.ID || nic.NetworkName == network.Name {
					attached = append(attached, machine.Name)
					if machine.Stack == stackName && !removeOrphans {
						retainedOrphans = append(retainedOrphans, machine.Name)
					}
					break
				}
			}
		}
		if len(attached) != 0 {
			sort.Strings(attached)
			fields := []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "attached machines", Lines: attached}}
			hint := "destroy or detach the attached machines before deleting the network"
			if len(retainedOrphans) != 0 {
				sort.Strings(retainedOrphans)
				fields = append(fields, diagnostic.Field{Label: "retained orphan machines", Lines: retainedOrphans})
				hint = "rerun stack teardown with '--remove-orphans'; detach any remaining listed machines first"
			}
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network cannot be deleted while machines use it", Fields: fields, Hint: hint}
		}
	}
	return nil
}

func orderedOwnedMachines(config Config, owned map[string]domain.Machine, savedOrder []string) ([]domain.Machine, error) {
	order := append([]string(nil), savedOrder...)
	if len(order) == 0 {
		var err error
		order, err = config.VMOrder()
		if err != nil {
			return nil, err
		}
	}
	result := make([]domain.Machine, 0, len(owned))
	used := make(map[string]bool, len(owned))
	for index := len(order) - 1; index >= 0; index-- {
		if machine, ok := owned[order[index]]; ok {
			result = append(result, machine)
			used[machine.Name] = true
		}
	}
	extra := make([]string, 0, len(owned)-len(result))
	for name := range owned {
		if !used[name] {
			extra = append(extra, name)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(extra)))
	for _, name := range extra {
		result = append(result, owned[name])
	}
	return result, nil
}

func pairUsesNetwork(pair domain.NetworkPair, networkID string) bool {
	for _, segment := range pair.Segments {
		if segment.NetworkID == networkID {
			return true
		}
	}
	return false
}

func invalidStackOperation(problem string) error {
	return invalidStackOperationCause(problem, nil)
}

func invalidStackOperationCause(problem string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "stack operation is unavailable", Fields: []diagnostic.Field{{Label: "problem", Value: problem}}, Cause: cause}
}

func staleStack(resource, name, problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "stack changed during the operation",
		Fields: []diagnostic.Field{{Label: resource, Value: name}, {Label: "change", Value: problem}},
		Hint:   "inspect the stack and retry the operation", Cause: ErrStackChanged,
	}
}

func NetworkName(local string, network NetworkConfig) string {
	if network.Name != "" {
		return network.Name
	}
	return local
}

func NICNetworkName(local string, networks map[string]NetworkConfig) string {
	if local == "default" {
		return local
	}
	network, declared := networks[local]
	if !declared {
		return local
	}
	return NetworkName(local, network)
}

func adoptionError(resource, name, owner, requestedStack string) error {
	if owner == "" {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack cannot adopt an existing " + resource, Fields: []diagnostic.Field{{Label: resource, Value: name}, {Label: "existing owner", Value: "unmanaged"}, {Label: "requested stack", Value: requestedStack}}, Hint: "rename or destroy the existing " + resource}
	}
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack cannot adopt a resource owned by another stack", Fields: []diagnostic.Field{{Label: resource, Value: name}, {Label: "existing stack", Value: owner}, {Label: "requested stack", Value: requestedStack}}, Hint: fmt.Sprintf("use 'vm stack inspect %q' to find and manage the owning stack", owner)}
}

func networkChanged(existing domain.Network, requestedMTU int) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack network configuration changed", Fields: []diagnostic.Field{{Label: "network", Value: existing.Name}, {Label: "current MTU", Value: fmt.Sprint(existing.MTU)}, {Label: "requested MTU", Value: fmt.Sprint(requestedMTU)}}, Hint: "run 'vm stack down' before recreating it"}
}

func networkOptionsChanged(existing domain.Network, requested domain.NetworkOptions) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "stack network options changed",
		Fields: []diagnostic.Field{
			{Label: "network", Value: existing.Name},
			{Label: "current forward-lldp", Value: fmt.Sprint(existing.Options.ForwardLLDP)},
			{Label: "requested forward-lldp", Value: fmt.Sprint(requested.ForwardLLDP)},
		},
		Hint: "run 'vm stack down' before recreating it",
	}
}

func machineChanged(machine, field string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack machine configuration changed", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "changed field", Value: field}}, Hint: "run 'vm stack down' before recreating it"}
}

func machineDriftLabel(field machinespec.Field) string {
	switch field {
	case machinespec.FieldIdentity, machinespec.FieldStack:
		return "machine configuration"
	case machinespec.FieldImage:
		return "image"
	case machinespec.FieldBoardType:
		return "board type"
	case machinespec.FieldArch:
		return "architecture"
	case machinespec.FieldMachineType:
		return "machine type"
	case machinespec.FieldCPUModel:
		return "CPU model"
	case machinespec.FieldCPUs:
		return "CPU count"
	case machinespec.FieldHugetlbBacked:
		return "HugeTLB memory backing"
	case machinespec.FieldMemoryMerge:
		return "memory merging"
	case machinespec.FieldTPM:
		return "TPM"
	case machinespec.FieldMemory:
		return "memory"
	case machinespec.FieldDiskController:
		return "primary disk controller"
	case machinespec.FieldNICModel:
		return "NIC model"
	case machinespec.FieldFirmware:
		return "firmware"
	case machinespec.FieldBootOrder:
		return "default boot order"
	case machinespec.FieldNetbootProtocols:
		return "netboot protocols"
	case machinespec.FieldNICs:
		return "network configuration"
	case machinespec.FieldAllowEgress:
		return "egress configuration"
	case machinespec.FieldPublications:
		return "port publications"
	case machinespec.FieldEnvironment:
		return "environment"
	case machinespec.FieldBootOnceNetwork, machinespec.FieldSSHUser:
		return "image configuration"
	case machinespec.FieldProbes:
		return "probe configuration"
	default:
		return string(field)
	}
}

func externalNetworkNotFound(stackName, network string) error {
	return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "external network not found", Fields: []diagnostic.Field{{Label: "stack", Value: stackName}, {Label: "requested network", Value: network}}, Hint: "create the network before running the stack"}
}

func referencedNetworkNotFound(stackName, machine, network string) error {
	return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "referenced network not found", Fields: []diagnostic.Field{{Label: "stack", Value: stackName}, {Label: "machine", Value: machine}, {Label: "requested network", Value: network}}, Hint: "create the network or declare it under 'networks' before running the stack"}
}

func stackMachineNotFound(stackName, machine string) error {
	return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "stack machine not found", Fields: []diagnostic.Field{{Label: "stack", Value: stackName}, {Label: "requested machine", Value: machine}}}
}

func machineOwnershipError(machine, requested, existing string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "machine is owned by another stack", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "requested stack", Value: requested}, {Label: "existing stack", Value: existing}}, Hint: fmt.Sprintf("use 'vm stack inspect %q' to find and manage the owning stack", existing)}
}

func networkPairDependency(stateDir, network, pairID string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network cannot be deleted while it belongs to a pair", Fields: []diagnostic.Field{{Label: "network", Value: network}, {Label: "network pair", Value: pairID}}, Hint: fmt.Sprintf("run 'sudo vm --state-dir %q network pair remove %s' first, then retry deletion", stateDir, pairID)}
}

// Firmware returns the registered firmware identity for immutable pin resolution.
func (t UpTargets) Firmware(name string) (domain.Machine, bool) {
	target, ok := t.machines[name]
	if !ok || target.existing == nil {
		return domain.Machine{}, false
	}
	m := target.existing
	return domain.Machine{Firmware: m.Firmware, FirmwareImage: m.FirmwareImage, FirmwareDigest: m.FirmwareDigest}, true
}
