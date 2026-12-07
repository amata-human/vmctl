// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/internal/vsock"
)

// CreateMachine is the typed machine-creation application capability.
type CreateMachine func(context.Context, CreateMachineRequest) (CreateMachineResponse, error)

// ResolveMachineImage resolves a user-selected image reference.
type ResolveMachineImage func(context.Context, string) (domain.Image, error)

// ResolveMachineNetwork resolves a user-selected network reference.
type ResolveMachineNetwork func(context.Context, string) (domain.Network, error)

// CreateResolvedMachine performs the canonical resource mutation after user
// intent has been resolved.
type CreateResolvedMachine func(context.Context, lifecycle.CreationRequest) (domain.Machine, error)

// MachineService groups machine application capabilities.
type MachineService struct {
	Wait              WaitMachine
	SetMachineType    func(context.Context, string, string) (domain.Machine, error)
	Create            CreateMachine
	Run               RunMachine
	List              ListMachines
	Inspect           InspectMachine
	InspectExact      InspectMachine
	Clone             CloneMachine
	Start             StartMachine
	Stop              ChangeMachineState
	Restart           RestartMachine
	Kill              ChangeMachineState
	Freeze            ChangeMachineState
	Unfreeze          ChangeMachineState
	Destroy           DestroyMachines
	Publish           PublishMachinePort
	Unpublish         UnpublishMachinePort
	ListPublications  ListMachinePublications
	Health            HealthMachines
	Logs              OpenMachineLogs
	Console           OpenMachineConsole
	Shell             OpenMachineShell
	CopyFiles         CopyMachineFiles
	AttachNetwork     AttachMachineNetwork
	DetachNetwork     DetachMachineNetwork
	DetachConfigDrive ChangeMachineState
}

// MachineNetworkValue is a typed network-scoped value obtained from command or
// SDK input. An empty Network never implies a default and is rejected.
type MachineNetworkValue struct {
	Network string
	Value   string
}

// CreateMachineRequest describes machine intent rather than a preassembled
// durable machine record.
type CreateMachineRequest struct {
	Name          string
	Image         string
	Architecture  string
	CPUs          int
	MemoryMiB     int
	AllowEgress   bool
	Networks      []string
	NetworkIPs    []MachineNetworkValue
	NetworkMACs   []MachineNetworkValue
	ProbeOverride *domain.ProbeOverride
}

// CreateMachineResponse contains the canonical created machine snapshot.
type CreateMachineResponse struct {
	Machine domain.Machine
}

// MachineServiceConfig supplies the named dependencies used to resolve and
// execute machine intent.
type MachineServiceConfig struct {
	MachineRetryCounts        func() map[string]int
	Wait                      WaitMachine
	ActiveMachineDone         func(machineID string) <-chan struct{}
	SetMachineType            func(context.Context, string, string) (domain.Machine, error)
	VMDConfig                 vmdconfig.VMDConfig
	ResolveImage              ResolveMachineImage
	ResolveNetwork            ResolveMachineNetwork
	CreateResolved            CreateResolvedMachine
	ListResolved              ListResolvedMachines
	ResolveMachine            ResolveMachine
	CloneResolved             CloneResolvedMachine
	ObserveDisk               ObserveMachineDisk
	StartResolved             StartResolvedMachine
	StopResolved              ChangeResolvedMachineState
	RestartResolved           RestartResolvedMachine
	KillResolved              ChangeResolvedMachineState
	FreezeResolved            ChangeResolvedMachineState
	UnfreezeResolved          ChangeResolvedMachineState
	DestroyResolved           DestroyResolvedMachine
	PublishResolved           PublishResolvedMachinePort
	UnpublishResolved         UnpublishResolvedMachinePort
	ListPublicationsResolved  ListResolvedMachinePublications
	WaitReady                 WaitMachineReady
	ObserveHealth             ObserveMachineHealth
	OpenConsole               OpenResolvedMachineConsole
	ConnectConsole            ConnectResolvedMachineConsole
	PrepareShell              PrepareResolvedMachineShell
	CopyFilesResolved         CopyResolvedMachineFiles
	AttachNetworkResolved     AttachResolvedMachineNetwork
	DetachNetworkResolved     DetachResolvedMachineNetwork
	DetachConfigDriveResolved ChangeResolvedMachineState
	// AllowReadinessWithoutProbe supports an injected readiness implementation
	// that does not depend on the machine's registered probe configuration.
	AllowReadinessWithoutProbe bool
	Emit                       EmitEvent

	HostArchitecture    string
	NewID               func() (string, error)
	Now                 func() time.Time
	ManagedSSHPublicKey ResolveManagedSSHPublicKey
}

// NewMachineService constructs the typed machine application capabilities.
func NewMachineService(config MachineServiceConfig) MachineService {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	service := machineApplication{config: config}
	return MachineService{
		Wait:           config.Wait,
		SetMachineType: config.SetMachineType,
		Create:         service.create, Run: service.run, List: service.list, Inspect: service.inspect, InspectExact: service.inspectExact, Clone: service.clone,
		Start: service.start, Stop: service.stop, Restart: service.restart,
		Kill: service.kill, Freeze: service.freeze, Unfreeze: service.unfreeze,
		Destroy: service.destroy, Publish: service.publish, Unpublish: service.unpublish,
		ListPublications: service.listPublications, Health: service.health,
		Logs: service.logs, Console: service.console, Shell: service.shell, CopyFiles: service.copyFiles,
		AttachNetwork:     service.attachNetwork,
		DetachNetwork:     service.detachNetwork,
		DetachConfigDrive: service.detachConfigDrive,
	}
}

type machineApplication struct {
	config MachineServiceConfig
}

func (s machineApplication) create(ctx context.Context, request CreateMachineRequest) (CreateMachineResponse, error) {
	if request.Name != "" && strings.TrimSpace(request.Name) == "" {
		return CreateMachineResponse{}, invalidMachineCreate("machine name is empty")
	}
	var registeredImage *domain.Image
	if request.Image != "" {
		if s.config.ResolveImage == nil {
			return CreateMachineResponse{}, unavailableMachineCreate("image resolver is unavailable")
		}
		image, err := s.config.ResolveImage(ctx, request.Image)
		if err != nil {
			return CreateMachineResponse{}, err
		}
		registeredImage = &image
	}
	newID := s.config.NewID
	if newID == nil {
		newID = identifier.New
	}
	id, err := newID()
	if err != nil {
		return CreateMachineResponse{}, err
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ActionTimeout)
	defer cancel()
	nics, err := s.resolveNICs(operationCtx, id, request)
	if err != nil {
		return CreateMachineResponse{}, err
	}
	resolved, err := machinespec.Resolve(machinespec.Input{
		ID: id, Name: request.Name, Source: machinespec.SourceCommand, VsockCID: vsock.CIDForID(id),
		HostArchitecture: s.config.HostArchitecture,
		Image:            registeredImage, ImageSource: machinespec.SourceCommand,
		NICs: nics,
		Overrides: machinespec.Overrides{
			Arch: request.Architecture, CPUs: request.CPUs, MemoryMiB: request.MemoryMiB,
			AllowEgress: request.AllowEgress, ProbeOverride: request.ProbeOverride, Source: machinespec.SourceCommand,
		},
	})
	if err != nil {
		return CreateMachineResponse{}, err
	}
	managedKey, managed, err := managedSSHPublicKey(ctx, s.config.ManagedSSHPublicKey)
	if err != nil {
		return CreateMachineResponse{}, err
	}
	if managed {
		if err := applyManagedSSHPublicKey(&resolved, managedKey); err != nil {
			return CreateMachineResponse{}, err
		}
	}
	if s.config.CreateResolved == nil {
		return CreateMachineResponse{}, unavailableMachineCreate("machine mutation service is unavailable")
	}
	now := s.config.Now
	if now == nil {
		now = time.Now
	}
	machine := machineFromResolvedSpec(resolved, now().UTC())
	created, err := s.config.CreateResolved(operationCtx, lifecycle.CreationRequest{Machine: machine, Image: registeredImage})
	if err != nil {
		return CreateMachineResponse{}, err
	}
	return CreateMachineResponse{Machine: created}, nil
}

func (s machineApplication) resolveNICs(ctx context.Context, machineID string, request CreateMachineRequest) ([]domain.MachineNIC, error) {
	if s.config.ResolveNetwork == nil {
		return nil, unavailableMachineCreate("network resolver is unavailable")
	}
	networkNames := append([]string(nil), request.Networks...)
	if len(networkNames) == 0 {
		networkNames = []string{"default"}
	}
	nics := make([]domain.MachineNIC, 0, len(networkNames))
	byName := make(map[string]int, len(networkNames))
	for _, requestedName := range networkNames {
		if _, duplicate := byName[requestedName]; duplicate {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network is attached more than once", Fields: []diagnostic.Field{{Label: "machine", Value: request.Name}, {Label: "network", Value: requestedName}}, Hint: "specify each network only once"}
		}
		resolved, err := s.config.ResolveNetwork(ctx, requestedName)
		if err != nil {
			return nil, err
		}
		byName[requestedName] = len(nics)
		nics = append(nics, domain.MachineNIC{
			NetworkID: resolved.ID, NetworkName: resolved.Name,
			MAC: network.MACForAttachment(machineID, resolved.ID),
		})
	}
	for _, requested := range request.NetworkIPs {
		index, err := networkValueIndex(requested, networkNames, byName, "IP")
		if err != nil {
			return nil, err
		}
		if nics[index].IP != "" {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network has more than one IP address", Fields: []diagnostic.Field{{Label: "network", Value: networkNames[index]}, {Label: "received IPs", Value: nics[index].IP + ", " + requested.Value}}, Hint: "specify at most one --ip value for each network"}
		}
		prefix, err := netip.ParsePrefix(requested.Value)
		if err != nil {
			return nil, invalidIP(requested, err)
		}
		nics[index].IP = prefix.String()
	}
	configuredMAC := make(map[int]bool, len(request.NetworkMACs))
	for _, requested := range request.NetworkMACs {
		index, err := networkValueIndex(requested, networkNames, byName, "MAC")
		if err != nil {
			return nil, err
		}
		if configuredMAC[index] {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network has more than one MAC address", Fields: []diagnostic.Field{{Label: "network", Value: networkNames[index]}}, Hint: "specify at most one --mac value for each network"}
		}
		nics[index].MAC, err = requestedMAC(requested.Value, machineID)
		if err != nil {
			return nil, err
		}
		configuredMAC[index] = true
	}
	return nics, nil
}

func networkValueIndex(requested MachineNetworkValue, networkNames []string, byName map[string]int, kind string) (int, error) {
	raw := requested.Value
	if requested.Network != "" {
		raw = requested.Network + ":" + requested.Value
	}
	index, found := byName[requested.Network]
	if found {
		if requested.Value == "" {
			return 0, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: kind + " value is required",
				Fields: []diagnostic.Field{{Label: "network", Value: requested.Network}, {Label: "received value", Value: raw}},
				Hint:   fmt.Sprintf("provide a value after '%s:'", requested.Network),
			}
		}
		return index, nil
	}
	if kind == "IP" {
		return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "IP address does not identify a network", Fields: []diagnostic.Field{{Label: "received IP", Value: raw}, {Label: "attached networks", Value: strings.Join(networkNames, ", ")}}, Hint: "use '--ip <network>:<CIDR>'"}
	}
	return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: kind + " does not identify a network", Fields: []diagnostic.Field{{Label: "received value", Value: raw}, {Label: "attached networks", Value: strings.Join(networkNames, ", ")}}, Hint: fmt.Sprintf("use '--%s <network>:%s'", strings.ToLower(kind), strings.ToLower(kind))}
}

func requestedMAC(raw, machineID string) (string, error) {
	if raw == "" {
		return network.MACForID(machineID), nil
	}
	mac, err := net.ParseMAC(raw)
	if err != nil || len(mac) != 6 {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "MAC address is invalid", Fields: []diagnostic.Field{{Label: "option", Value: "--mac"}, {Label: "received value", Value: raw}, {Label: "expected format", Value: "a unicast 48-bit MAC address"}}, Cause: err}
	}
	if mac[0]&1 != 0 {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "MAC address is multicast", Fields: []diagnostic.Field{{Label: "received value", Value: raw}, {Label: "expected", Value: "a unicast MAC address"}}}
	}
	return mac.String(), nil
}

func invalidIP(requested MachineNetworkValue, cause error) error {
	raw := requested.Value
	if requested.Network != "" {
		raw = requested.Network + ":" + requested.Value
	}
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "IP address is invalid", Fields: []diagnostic.Field{{Label: "option", Value: "--ip"}, {Label: "received value", Value: raw}, {Label: "expected format", Value: "<network>:<CIDR>"}}, Cause: cause}
}

func machineFromResolvedSpec(spec machinespec.ResolvedMachineSpec, createdAt time.Time) domain.Machine {
	var selected *domain.QEMURuntime
	if spec.Platform != nil {
		identity := spec.Platform.Runtime
		selected = &identity
	}
	return domain.Machine{
		QEMU: selected,
		ID:   spec.ID, Name: spec.Name, Stack: spec.Stack,
		Image: spec.Image.Tag, BackingImageID: spec.Image.ID, BackingImageHash: spec.Image.Hash,
		BoardType: spec.BoardType, Arch: spec.Arch, MachineType: spec.MachineType, CPUModel: spec.CPUModel,
		SMBIOSManufacturer: spec.SMBIOSManufacturer, SMBIOSProduct: spec.SMBIOSProduct, SMBIOSSerial: spec.SMBIOSSerial,
		CPUs: spec.CPUs, MemoryMiB: spec.MemoryMiB, HugetlbBacked: spec.HugetlbBacked, MemoryMergeDisabled: spec.MemoryMergeDisabled, TPM: spec.TPM, NICModel: spec.NICModel, PrimaryDisk: domain.DiskAttachment{Controller: spec.Disk.Controller}, Firmware: spec.Firmware, FirmwareImage: spec.FirmwareImage, FirmwareDigest: spec.FirmwareDigest, NetbootProtocols: append([]string(nil), spec.NetbootProtocols...), BootOrder: append([]string(nil), spec.BootOrder...),
		NICs: append([]domain.MachineNIC(nil), spec.NICs...), AllowEgress: spec.AllowEgress,
		Publications: append([]domain.PortPublication(nil), spec.Publications...),
		Env:          maps.Clone(spec.Environment), BootOnceNetwork: spec.BootOnceNetwork,
		// Seed the image's first-boot preference once, when registering a new
		// machine. The immutable image intent must not re-arm subsequent starts.
		BootSetting: initialBootSetting(spec.ID, spec.BootOnceNetwork),
		VsockCID:    spec.VsockCID, SSHUser: spec.SSHUser,
		ImageProbes: spec.ImageProbes, ProbeOverride: spec.ProbeOverride, Probes: spec.Probes,
		State: domain.MachineStopped, CreatedAt: createdAt,
	}
}

func invalidMachineCreate(reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "machine creation request is invalid", Fields: []diagnostic.Field{{Label: "reason", Value: reason}}}
}

func unavailableMachineCreate(reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine creation service is unavailable", Fields: []diagnostic.Field{{Label: "reason", Value: reason}}}
}

func initialBootSetting(id string, network bool) *domain.BootSetting {
	if !network {
		return nil
	}
	return &domain.BootSetting{ID: "initial-" + id, Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}
}
