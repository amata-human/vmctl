// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/identity"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/network"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/internal/vsock"
	"github.com/google/go-containerregistry/pkg/name"
)

type BuildStack func(context.Context, StackBuildRequest) (StackBuildResponse, error)
type PrepareStackUp func(context.Context, StackUpRequest) (StackUpPlan, error)
type ApplyStackUp func(context.Context, ApplyStackUpRequest) (StackResponse, error)
type ListStack func(context.Context, StackListRequest) (StackListResponse, error)
type ListStackDeployments func(context.Context, StackCatalogRequest) (StackCatalogResponse, error)
type InspectStackDeployment func(context.Context, StackTargetRequest) (StackInspectResponse, error)
type DownRegisteredStack func(context.Context, StackTargetRequest) (StackResponse, error)
type StopStack func(context.Context, vmstack.Config, []string) (StackResponse, error)
type DownStack func(context.Context, vmstack.Config, vmstack.DownOptions) (StackResponse, error)

type ResolveStackUp func(context.Context, vmstack.Config) (vmstack.UpTargets, error)
type ApplyResolvedStackUp func(context.Context, vmstack.Config, vmstack.UpTargets, vmstack.UpRequest) (vmstack.Result, error)
type ListResolvedStackDeployments func(context.Context) ([]vmstack.Deployment, error)
type InspectResolvedStackDeployment func(context.Context, string) (vmstack.Deployment, error)
type DownResolvedRegisteredStack func(context.Context, string, vmstack.DownOptions) (vmstack.Result, error)
type StopResolvedStack func(context.Context, vmstack.Config, []string) (vmstack.Result, error)
type DownResolvedStack func(context.Context, vmstack.Config, vmstack.DownOptions) (vmstack.Result, error)
type LookupEnvironment func(string) (string, bool)

type StackService struct {
	RepairCheckpoint func(context.Context, string, string) error
	Relayer          func(context.Context, string, string) error
	FreezeProtected  func(context.Context, string, string, string) error
	RestoreProtected func(context.Context, string, string) error
	PushBundle       func(context.Context, name.Reference, string, bool) (string, error)
	PullBundle       func(context.Context, name.Reference, string) (string, error)
	Freeze           func(context.Context, string, string) error
	Restore          func(context.Context, string) error
	Build            BuildStack
	Push             PushStack
	Pull             PullStack
	PrepareUp        PrepareStackUp
	Up               ApplyStackUp
	List             ListStack
	ListDeployments  ListStackDeployments
	Inspect          InspectStackDeployment
	Identity         InspectStackIdentity
	DownRegistered   DownRegisteredStack
	Stop             StopStack
	Down             DownStack
}

type StackServiceConfig struct {
	ResolvePlatform           func(context.Context, domain.RequestedPlatform, *domain.QEMURuntime) (domain.ResolvedPlatform, error)
	FirmwarePackages          *firmwarepackage.Service
	VMDConfig                 vmdconfig.VMDConfig
	ResolveUpResolved         ResolveStackUp
	UpResolved                ApplyResolvedStackUp
	ListDeploymentsResolved   ListResolvedStackDeployments
	InspectDeploymentResolved InspectResolvedStackDeployment
	DownRegisteredResolved    DownResolvedRegisteredStack
	StopResolved              StopResolvedStack
	DownResolved              DownResolvedStack
	BuildImage                BuildImage
	PushImage                 PushImage
	PullImage                 PullImage
	ResolveImage              ResolveImage
	ResolveNetwork            ResolveNetworkTarget
	ListMachines              ListResolvedMachines
	ObserveHealth             ObserveMachineHealth

	LookupEnv                  LookupEnvironment
	HostArchitecture           string
	AllowReadinessWithoutProbe bool
	ManagedSSHPublicKey        ResolveManagedSSHPublicKey
	StackSSHKey                func(context.Context, string) (identity.Key, error)
	StackSSHIdentity           func(context.Context, string) (identity.Identity, error)
	Devices                    *device.Service
}

type StackBuildRequest struct {
	Config  vmstack.Config
	Targets []string
	NoCache bool
}

type StackBuildResponse struct {
	Images []domain.Image
}

type StackUpRequest struct {
	Config        vmstack.Config
	RebuildImages bool
	ForceRestart  bool
	NoCache       bool
	PullPolicy    string
}

type StackUpPlan struct {
	config      vmstack.Config
	targets     vmstack.UpTargets
	request     vmstack.UpRequest
	BuiltImages []domain.Image
}

type ApplyStackUpRequest struct {
	Plan              StackUpPlan
	RestartAuthorized bool
}

type StackResponse struct {
	Result vmstack.Result
}

type StackListRequest struct {
	Config      vmstack.Config
	CheckHealth bool
	Timeout     time.Duration
}

type StackCatalogRequest struct{}

type StackTargetRequest struct {
	Name    string
	Force   bool
	Volumes bool
}

type StackCatalogResponse struct {
	Stacks []vmstack.Deployment
}

type StackInspectResponse struct {
	Stack vmstack.Deployment
}

// StackIdentityResponse names a stack's guest SSH identity: the materialized
// private key path and the public key. The private key itself is never returned.
type StackIdentityResponse struct {
	Name           string
	PrivateKeyPath string
	PublicKey      string
}

type InspectStackIdentity func(context.Context, StackTargetRequest) (StackIdentityResponse, error)

type StackMachineStatus struct {
	Machine domain.Machine
	Health  string
	Detail  string
}

type StackListResponse struct {
	Machines []StackMachineStatus
	Failed   bool
}

const StackHealthConcurrency = 8

type stackApplication struct {
	config StackServiceConfig
}

func NewStackService(config StackServiceConfig) StackService {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	service := stackApplication{config: config}
	result := StackService{Push: service.push, Pull: service.pull}
	if config.BuildImage != nil {
		result.Build = service.build
	}
	if config.ResolveUpResolved != nil && config.ResolveImage != nil && config.ResolveNetwork != nil {
		result.PrepareUp = service.prepareUp
	}
	if config.UpResolved != nil {
		result.Up = service.up
	}
	if config.ListDeploymentsResolved != nil {
		result.ListDeployments = service.listDeployments
	}
	if config.InspectDeploymentResolved != nil {
		result.Inspect = service.inspectDeployment
	}
	if config.StackSSHIdentity != nil {
		result.Identity = service.identity
	}
	if config.DownRegisteredResolved != nil {
		result.DownRegistered = service.downRegistered
	}
	if config.ListMachines != nil {
		result.List = service.list
	}
	if config.StopResolved != nil {
		result.Stop = service.stop
	}
	if config.DownResolved != nil {
		result.Down = service.down
	}
	return result
}

func (s stackApplication) build(ctx context.Context, request StackBuildRequest) (StackBuildResponse, error) {
	return s.buildImages(ctx, request, true)
}

func (s stackApplication) buildImages(ctx context.Context, request StackBuildRequest, prepareAssets bool) (StackBuildResponse, error) {
	if err := request.Config.RequireRuntimeSupport("build"); err != nil {
		return StackBuildResponse{}, err
	}
	if request.Config.Version == vmstack.FormatVersionV7 {
		if err := request.Config.Validate(); err != nil {
			return StackBuildResponse{}, err
		}
	}
	// Legacy formats retain their existing validation and preparation order.
	if prepareAssets && request.Config.Version != vmstack.FormatVersionV7 {
		if _, err := s.prepareDevices(ctx, request.Config); err != nil {
			return StackBuildResponse{}, err
		}
	}
	builds := request.Config.ImageBuilds()
	buildTargets := make(map[string]struct{})
	if len(request.Targets) == 0 {
		for tag := range builds {
			buildTargets[tag] = struct{}{}
		}
	} else {
		for _, target := range request.Targets {
			if _, ok := builds[target]; ok {
				buildTargets[target] = struct{}{}
				continue
			}
			if vm, ok := request.Config.VMs[target]; ok {
				if _, declared := builds[vm.Image]; !declared {
					return StackBuildResponse{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "stack build target has no declared build", Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}, {Label: "requested target", Value: target}, {Label: "image", Value: vm.Image}}, Hint: "select a VM with an image build or select a buildable image tag"}
				}
				buildTargets[vm.Image] = struct{}{}
				continue
			}
			return StackBuildResponse{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "stack build target not found", Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}, {Label: "requested target", Value: target}}, Hint: "select a buildable image tag or VM"}
		}
	}
	if request.Config.Version == vmstack.FormatVersionV7 {
		if err := request.Config.ValidateImageBuilds(vmstack.SortedKeys(buildTargets)); err != nil {
			return StackBuildResponse{}, err
		}
		if prepareAssets {
			if _, err := s.prepareDevices(ctx, request.Config); err != nil {
				return StackBuildResponse{}, err
			}
		}
	}
	if prepareAssets {
		if err := s.prepareFirmwareBuild(ctx, request); err != nil {
			return StackBuildResponse{}, err
		}
	}
	if len(buildTargets) != 0 && s.config.BuildImage == nil {
		return StackBuildResponse{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack build capability is unavailable"}
	}
	response := StackBuildResponse{Images: make([]domain.Image, 0, len(buildTargets))}
	for _, tag := range vmstack.SortedKeys(buildTargets) {
		build := builds[tag]
		built, err := s.config.BuildImage(ctx, BuildImageRequest{
			Tag: tag, Directory: build.Path, Arguments: build.Arguments, NoCache: request.NoCache,
		})
		if err != nil {
			return response, err
		}
		response.Images = append(response.Images, built.Image)
	}
	return response, nil
}

func (s stackApplication) prepareUp(ctx context.Context, request StackUpRequest) (StackUpPlan, error) {
	plan := StackUpPlan{config: request.Config}
	if err := request.Config.RequireRuntimeSupport("up"); err != nil {
		return plan, err
	}
	pullPolicy, err := stackPullPolicy(request.Config, request.PullPolicy)
	if err != nil {
		return plan, err
	}
	environments, err := s.resolveEnvironments(request.Config)
	if err != nil {
		return plan, err
	}
	var keyID string
	resolveKey := s.config.ManagedSSHPublicKey
	if s.config.StackSSHKey != nil {
		key, keyErr := s.config.StackSSHKey(ctx, request.Config.Name)
		if keyErr != nil {
			return plan, keyErr
		}
		keyID = key.ID
		if keyID != "" {
			resolveKey = func(context.Context) (string, error) { return key.PublicKey() }
		}
	}
	managedKey, managed, err := managedSSHPublicKey(ctx, resolveKey)
	if err != nil {
		return plan, err
	}
	resolvedImages := make(map[string]domain.Image)
	if request.Config.Version == vmstack.FormatVersion {
		plan.targets, err = s.config.ResolveUpResolved(ctx, request.Config)
		if err != nil {
			return plan, err
		}
	}
	if request.Config.Version == vmstack.FormatVersionV7 {
		resolvedImages, plan.BuiltImages, err = s.preparePublishedImages(ctx, request, pullPolicy)
		if err != nil {
			return plan, err
		}
	} else if request.Config.Version == vmstack.FormatVersionV2 || request.Config.Version == vmstack.FormatVersionV3 || request.Config.Version == vmstack.FormatVersionV4 || request.Config.Version == vmstack.FormatVersionV5 || request.Config.Version == vmstack.FormatVersionV6 {
		if request.RebuildImages {
			if _, err := s.resolveImages(ctx, request.Config, false); err != nil {
				return plan, err
			}
			built, err := s.buildImages(ctx, StackBuildRequest{Config: request.Config, NoCache: request.NoCache}, false)
			plan.BuiltImages = append(plan.BuiltImages, built.Images...)
			if err != nil {
				return plan, err
			}
		}
		resolvedImages, err = s.resolveImages(ctx, request.Config, true)
		if err != nil {
			return plan, err
		}
	} else if request.RebuildImages {
		built, err := s.buildImages(ctx, StackBuildRequest{Config: request.Config, NoCache: request.NoCache}, false)
		plan.BuiltImages = append(plan.BuiltImages, built.Images...)
		if err != nil {
			return plan, err
		}
	} else {
		for _, tag := range vmstack.SortedKeys(request.Config.Images) {
			if _, err := s.config.ResolveImage(ctx, tag); err != nil {
				if !errors.Is(err, identifier.ErrNotFound) {
					return plan, err
				}
				built, buildErr := s.buildImages(ctx, StackBuildRequest{Config: request.Config, Targets: []string{tag}}, false)
				plan.BuiltImages = append(plan.BuiltImages, built.Images...)
				if buildErr != nil {
					return plan, buildErr
				}
			}
		}
	}
	if request.Config.Version == vmstack.FormatVersionV2 || request.Config.Version == vmstack.FormatVersionV3 || request.Config.Version == vmstack.FormatVersionV4 || request.Config.Version == vmstack.FormatVersionV5 || request.Config.Version == vmstack.FormatVersionV6 || request.Config.Version == vmstack.FormatVersionV7 {
		plan.targets, err = s.config.ResolveUpResolved(ctx, request.Config)
		if err != nil {
			return plan, err
		}
	}
	plan.request = vmstack.UpRequest{
		SSHKeyID: keyID,
		Config:   request.Config, Machines: make(map[string]vmstack.ResolvedMachine, len(request.Config.VMs)),
		RestartAuthorized: request.ForceRestart, ForceRestart: request.ForceRestart,
	}
	devices, err := s.prepareDevices(ctx, request.Config, true)
	if err != nil {
		return plan, err
	}
	for _, name := range vmstack.SortedKeys(devices) {
		desired := devices[name]
		expected, err := s.config.Devices.Resolve(ctx, desired.ID)
		if errors.Is(err, identifier.ErrNotFound) {
			continue
		}
		if err != nil {
			return plan, err
		}
		// A changed image reference or rebuilt source package is applied through
		// the same verified update; an unchanged package leaves the device as-is.
		if expected.Image != desired.Image || expected.Build != desired.Build || expected.ImageDigest != desired.ImageDigest || expected.Library != desired.Library || !maps.Equal(expected.Parameters, desired.Parameters) {
			plan.request.DeviceUpdates = append(plan.request.DeviceUpdates, domain.DeviceImageUpdate{Expected: expected, Desired: desired})
		}
	}
	plannedNetworks := plan.targets.Networks()
	for _, name := range vmstack.SortedKeys(request.Config.VMs) {
		vm := request.Config.VMs[name]
		image, ok := resolvedImages[vm.Image]
		if !ok {
			image, err = s.config.ResolveImage(ctx, vm.Image)
			if err != nil {
				return plan, err
			}
		}
		target, ok := plan.targets.Machine(name)
		if !ok {
			return plan, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "resolved stack machine target is missing", Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}, {Label: "machine", Value: name}}}
		}
		spec, err := s.resolveMachineSpec(ctx, request.Config, name, vm, target.ID, &image, environments[name], plannedNetworks)
		if err != nil {
			return plan, err
		}
		if s.config.ResolvePlatform != nil {
			requested, err := domain.ParseRequestedPlatform(spec.Arch, spec.MachineType)
			if err != nil {
				return plan, err
			}
			machineType, runtime := plan.targets.MachinePlatform(name)
			selection := requested
			if machineType != "" && domain.MachineTypeMatches(spec.MachineType, machineType, spec.Arch) {
				selection, err = domain.ParseRequestedPlatform(spec.Arch, machineType)
				if err != nil {
					return plan, err
				}
			} else {
				runtime = nil
			}
			platform, err := s.config.ResolvePlatform(ctx, selection, runtime)
			if err != nil {
				return plan, err
			}
			platform.Requested = requested
			spec.MachineType, spec.Platform = platform.Machine, &platform
		}
		if vm.FirmwareImage != nil {
			digest := ""
			if previous, ok := plan.targets.Firmware(name); ok && previous.FirmwareImage == vm.FirmwareImage.Image {
				digest = previous.FirmwareDigest
			}
			entry, err := s.config.FirmwarePackages.Prepare(ctx, vm.FirmwareImage.Image, digest, spec.Arch, spec.MachineType)
			if err != nil {
				return plan, err
			}
			spec.Firmware = entry.FirmwarePath
			spec.FirmwareImage = vm.FirmwareImage.Image
			spec.FirmwareDigest = entry.Digest
			spec.Provenance.Fields[machinespec.FieldFirmware] = machinespec.SourceStack
		}
		if managed {
			if err := applyStackSSHPublicKey(&spec, managedKey, plan.targets.MachineEnvironment(name)); err != nil {
				return plan, err
			}
		}
		accelerator, err := acceleratorPolicy(vm.Accelerator)
		if err != nil {
			return plan, err
		}
		if vm.WaitReady && !s.config.AllowReadinessWithoutProbe && (spec.Probes == nil || spec.Probes.Readiness == nil) {
			return plan, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "machine cannot wait for a disabled readiness probe",
				Fields: []diagnostic.Field{{Label: "machine", Value: spec.Name}, {Label: "image", Value: spec.Image.Tag}},
				Hint:   "enable the readiness probe or omit '--wait-ready'",
			}
		}
		plan.request.Machines[name] = vmstack.ResolvedMachine{
			Spec: spec, Image: image, Accelerator: accelerator, WaitReady: vm.WaitReady, ReadyTimeout: vm.ReadyTimeout,
		}
		resolvedMachine := plan.request.Machines[name]
		i2cBindings := domain.I2CBindings{}
		for _, binding := range vmstack.SortedKeys(vm.Devices) {
			configured := vm.Devices[binding]
			d := devices[configured.Source]
			layout := d.Descriptor.Ports[configured.Port]
			if layout.I2C != nil {
				if err := i2cBindings.Claim(spec.BoardType, binding, configured.PCIAddress, *layout.I2C); err != nil {
					return plan, err
				}
			}
			if layout.UsesUSB(d.Parameters) {
				fields := []diagnostic.Field{{Label: "VM", Value: name}, {Label: "board", Value: spec.MachineType}, {Label: "attachment", Value: binding}, {Label: "port", Value: configured.Port}}
				if spec.BoardType != domain.BlueFieldBMCBoard && !domain.SupportsNativePCI(spec.Arch, spec.MachineType) {
					return plan, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "board cannot attach the requested native USB peripheral", Fields: fields}
				}
				if configured.PCIAddress != "" {
					return plan, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "USB port cannot have a PCI address", Fields: fields}
				}
			}
			if configured.Network != "" && !d.Descriptor.Ports[configured.Port].Network {
				return plan, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device port does not support a network uplink", Fields: []diagnostic.Field{{Label: "VM", Value: name}, {Label: "attachment", Value: binding}, {Label: "port", Value: configured.Port}}}
			}
			if d.Descriptor.Ports[configured.Port].Chip && configured.PCIAddress != "" {
				return plan, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "power-only device port cannot have a PCI address",
					Fields: []diagnostic.Field{{Label: "VM", Value: name}, {Label: "attachment", Value: binding}},
					Hint:   "omit pci_address from the power-only attachment"}
			}
			if !d.Descriptor.Ports[configured.Port].Chip {
				if layout.I2C == nil && !layout.UsesUSB(d.Parameters) && !domain.SupportsNativePCI(spec.Arch, spec.MachineType) {
					board := spec.BoardType
					if board == "" {
						board = domain.MachineTypeFamily(spec.MachineType)
					}
					return plan, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device port requires a native PCI function, which this guest platform does not support",
						Fields: []diagnostic.Field{{Label: "VM", Value: name}, {Label: "board", Value: board}, {Label: "architecture", Value: spec.Arch}, {Label: "binding", Value: binding}, {Label: "device", Value: configured.Source}, {Label: "port", Value: configured.Port}}}
				}
				if err := s.config.Devices.CheckImageGuest(ctx, d, domain.Machine{Arch: spec.Arch, MachineType: spec.MachineType}); err != nil {
					return plan, err
				}
			}
			for _, port := range d.Ports {
				if port.Name == configured.Port {
					resolvedMachine.Devices = append(resolvedMachine.Devices, domain.DeviceAttachment{Parameters: d.Parameters, PCIAddress: configured.PCIAddress, Lifecycle: append([]string(nil), configured.Lifecycle...), Name: binding, DeviceID: d.ID, Source: d.Name, Port: port.Name, Library: d.Library, Descriptor: d.Descriptor, Policy: port.Policy, Peers: port.Peers})
				}
			}
		}
		for _, configuredVolume := range vm.Volumes {
			volume, ok := plan.targets.Volume(configuredVolume.Source)
			if !ok {
				return plan, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "resolved stack volume target is missing", Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}, {Label: "machine", Value: name}, {Label: "volume", Value: configuredVolume.Source}}}
			}
			resolvedMachine.Volumes = append(resolvedMachine.Volumes, domain.VolumeAttachment{
				AttachmentName: configuredVolume.Name, VolumeID: volume.ID, Name: volume.Name, Path: volume.Path, ReadOnly: configuredVolume.ReadOnly, Controller: configuredVolume.Controller,
			})
		}
		plan.request.Machines[name] = resolvedMachine
	}
	// All machines and packages have passed preflight. Only now register new
	// device identities; network and VM creation remain in the apply phase.
	for _, name := range vmstack.SortedKeys(devices) {
		d := devices[name]
		if _, err := s.config.Devices.Resolve(ctx, d.ID); errors.Is(err, identifier.ErrNotFound) {
			if _, err := s.config.Devices.Materialize(ctx, d); err != nil {
				return plan, err
			}
		} else if err != nil {
			return plan, err
		}
	}
	return plan, nil
}

func (s stackApplication) resolveEnvironments(config vmstack.Config) (map[string]map[string]string, error) {
	lookup := s.config.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	result := make(map[string]map[string]string, len(config.VMs))
	for _, name := range vmstack.SortedKeys(config.VMs) {
		configured := config.VMs[name]
		if _, declared := configured.Env[guestenv.SSHAuthorizedKeyEnvironment]; declared {
			configured.Env = maps.Clone(configured.Env)
			delete(configured.Env, guestenv.SSHAuthorizedKeyEnvironment)
		}
		resolved, err := configured.ResolveEnv(lookup)
		if err != nil {
			var missing *vmstack.MissingEnvironmentError
			if errors.As(err, &missing) {
				return nil, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "required environment variable is not set", Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "machine", Value: name}, {Label: "guest variable", Value: missing.Guest}, {Label: "expected host variable", Value: missing.Host}}, Hint: fmt.Sprintf("set '%s' before running 'vm stack up'", missing.Host), Cause: err}
			}
			return nil, err
		}
		result[name] = resolved
	}
	return result, nil
}

func (s stackApplication) resolveImages(ctx context.Context, config vmstack.Config, includeBuildable bool) (map[string]domain.Image, error) {
	builds := config.ImageBuilds()
	machinesByImage := make(map[string][]string)
	for _, name := range vmstack.SortedKeys(config.VMs) {
		tag := config.VMs[name].Image
		if !includeBuildable {
			if _, buildable := builds[tag]; buildable {
				continue
			}
		}
		machinesByImage[tag] = append(machinesByImage[tag], name)
	}
	resolved := make(map[string]domain.Image, len(machinesByImage))
	var missing []string
	for _, tag := range vmstack.SortedKeys(machinesByImage) {
		image, err := s.config.ResolveImage(ctx, tag)
		if err == nil {
			resolved[tag] = image
			continue
		}
		if !errors.Is(err, identifier.ErrNotFound) {
			return nil, err
		}
		missing = append(missing, fmt.Sprintf("%s (machines: %s)", tag, strings.Join(machinesByImage[tag], ", ")))
	}
	if len(missing) != 0 {
		return nil, &diagnostic.Error{
			Code: diagnostic.CodeNotFound, Summary: "stack images are unavailable",
			Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "missing images", Lines: missing}},
			Hint:   "run 'vm stack build' or rerun 'vm stack up --build', then retry",
		}
	}
	return resolved, nil
}

func (s stackApplication) resolveMachineSpec(ctx context.Context, config vmstack.Config, name string, vm vmstack.VMConfig, machineID string, image *domain.Image, environment map[string]string, networks map[string]domain.Network) (machinespec.ResolvedMachineSpec, error) {
	nics, err := s.resolveMachineNICs(ctx, config, name, vm, machineID, networks)
	if err != nil {
		return machinespec.ResolvedMachineSpec{}, err
	}
	publications := make([]domain.PortPublication, len(vm.Publish))
	for index, publication := range vm.Publish {
		publications[index] = domain.PortPublication{ListenAddress: "127.0.0.1", HostPort: publication.HostPort, GuestPort: publication.GuestPort, Protocol: publication.Protocol}
	}
	var probeOverride *domain.ProbeOverride
	if vm.Probes != nil {
		probeOverride = vm.Probes.Override
	}
	smbios := vmstack.SMBIOSConfig{}
	if vm.SMBIOS != nil {
		smbios = *vm.SMBIOS
	}
	vm = vm.WithBoardDefaults()
	var boardType string
	if vm.Board != nil {
		boardType = vm.Board.Type
		if image.VirtualSizeBytes != 128<<20 {
			return machinespec.ResolvedMachineSpec{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "writable board flash image has the wrong size",
				Fields: []diagnostic.Field{{Label: "machine", Value: name}, {Label: "board", Value: boardType}, {Label: "expected bytes", Value: "134217728"}, {Label: "actual bytes", Value: fmt.Sprint(image.VirtualSizeBytes)}}}
		}
	}
	return machinespec.Resolve(machinespec.Input{
		ID: machineID, Name: name, Stack: config.Name, Source: machinespec.SourceStack,
		VsockCID: vsock.CIDForID(machineID), HostArchitecture: s.config.HostArchitecture,
		Image: image, ImageSource: machinespec.SourceStack,
		NICs: nics, Publications: publications,
		Overrides: machinespec.Overrides{
			BoardType: boardType, Arch: vm.Arch, MachineType: vm.MachineType, CPUModel: vm.CPUModel, NICModel: vm.NICModel, Disk: domain.DiskAttachment{Controller: vm.Disk.Controller}, SMBIOSManufacturer: smbios.Manufacturer, SMBIOSProduct: smbios.Product, SMBIOSSerial: smbios.Serial, Firmware: vm.Firmware, NetbootProtocols: vm.NetbootProtocols(), CPUs: vm.CPUs, MemoryMiB: vm.MemoryMiB, HugetlbBacked: vm.HugetlbBacked, MemoryMergeDisabled: vm.MemoryMerge != nil && !*vm.MemoryMerge, TPM: vm.TPM != nil, AllowEgress: vm.AllowEgress, BootOrder: vm.BootOrderSources(),
			Environment: environment, ProbeOverride: probeOverride, Source: machinespec.SourceStack,
		},
	})
}

func (s stackApplication) resolveMachineNICs(ctx context.Context, config vmstack.Config, machineName string, vm vmstack.VMConfig, machineID string, networks map[string]domain.Network) ([]domain.MachineNIC, error) {
	requests := append([]vmstack.NICConfig(nil), vm.NICs...)
	bindings := make(map[int]string)
	for _, binding := range vmstack.SortedKeys(vm.Devices) {
		if name := vm.Devices[binding].Network; name != "" {
			bindings[len(requests)] = binding
			requests = append(requests, vmstack.NICConfig{Network: name})
		}
	}
	nics := make([]domain.MachineNIC, 0, len(requests))
	attached := make(map[string]struct{}, len(vm.NICs))
	for index, requested := range requests {
		networkName := vmstack.NICNetworkName(requested.Network, config.Networks)
		if _, duplicate := attached[networkName]; duplicate && config.Version != vmstack.FormatVersionV1 {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network is attached more than once", Fields: []diagnostic.Field{{Label: "machine", Value: machineName}, {Label: "network", Value: networkName}}, Hint: "specify each network only once"}
		}
		resolved, ok := networks[networkName]
		if !ok {
			var err error
			resolved, err = s.config.ResolveNetwork(ctx, networkName)
			if err != nil {
				return nil, err
			}
		}
		identity := resolved.ID
		if requested.Name != "" {
			identity = domain.NamedNICAttachmentID(requested.Name)
		}
		mac := network.MACForAttachment(machineID, identity)
		if requested.MAC != "" {
			requestedValue, err := requestedMAC(requested.MAC, machineID)
			if err != nil {
				return nil, err
			}
			mac = requestedValue
		}
		if bindings[index] != "" {
			mac = ""
		} // The native model owns its Ethernet identity.
		attachmentName := requested.Name
		if bindings[index] != "" && config.Version == vmstack.FormatVersionV1 {
			attachmentName = "device:" + bindings[index]
		}
		nics = append(nics, domain.MachineNIC{AttachmentName: attachmentName, NativeDevice: bindings[index], NetworkID: resolved.ID, NetworkName: resolved.Name, MAC: mac, IP: requested.IP})
		attached[networkName] = struct{}{}
	}
	return nics, nil
}

func (s stackApplication) up(ctx context.Context, request ApplyStackUpRequest) (StackResponse, error) {
	if err := request.Plan.config.RequireRuntimeSupport("up"); err != nil {
		return StackResponse{}, err
	}
	resolved := request.Plan.request
	if request.RestartAuthorized {
		resolved.RestartAuthorized = true
	}
	result, err := s.config.UpResolved(ctx, request.Plan.config, request.Plan.targets, resolved)
	return StackResponse{Result: result}, err
}

func (s stackApplication) list(ctx context.Context, request StackListRequest) (StackListResponse, error) {
	if err := request.Config.RequireRuntimeSupport("ps"); err != nil {
		return StackListResponse{}, err
	}
	machines, err := s.config.ListMachines(ctx)
	if err != nil {
		return StackListResponse{}, err
	}
	selected := make([]domain.Machine, 0, len(machines))
	for _, machine := range machines {
		if machine.Stack == request.Config.Name {
			selected = append(selected, machine)
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Name < selected[j].Name })
	response := StackListResponse{Machines: make([]StackMachineStatus, len(selected))}
	for index, machine := range selected {
		response.Machines[index].Machine = machine
	}
	if !request.CheckHealth {
		return response, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	jobs := make(chan int)
	failures := make([]error, len(selected))
	workerCount := min(StackHealthConcurrency, len(selected))
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for index := range jobs {
				response.Machines[index], failures[index] = s.checkMachineHealth(checkCtx, selected[index])
			}
		}()
	}
	for index := range selected {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
	for index, status := range response.Machines {
		if failures[index] != nil {
			return response, failures[index]
		}
		response.Failed = response.Failed || status.Health != string(domain.ProbeHealthy)
	}
	return response, nil
}

func (s stackApplication) listDeployments(ctx context.Context, _ StackCatalogRequest) (StackCatalogResponse, error) {
	stacks, err := s.config.ListDeploymentsResolved(ctx)
	return StackCatalogResponse{Stacks: stacks}, err
}

func (s stackApplication) inspectDeployment(ctx context.Context, request StackTargetRequest) (StackInspectResponse, error) {
	stack, err := s.config.InspectDeploymentResolved(ctx, request.Name)
	return StackInspectResponse{Stack: stack}, err
}

func (s stackApplication) identity(ctx context.Context, request StackTargetRequest) (StackIdentityResponse, error) {
	sshIdentity, err := s.config.StackSSHIdentity(ctx, request.Name)
	if errors.Is(err, identifier.ErrNotFound) {
		return StackIdentityResponse{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "stack is not registered",
			Fields: []diagnostic.Field{{Label: "stack", Value: request.Name}}, Hint: "run 'vm stack list' to see known stacks", Cause: err}
	}
	if err != nil {
		return StackIdentityResponse{}, err
	}
	return StackIdentityResponse{Name: request.Name, PrivateKeyPath: sshIdentity.PrivateKeyPath, PublicKey: strings.TrimSpace(sshIdentity.PublicKey)}, nil
}

func (s stackApplication) downRegistered(ctx context.Context, request StackTargetRequest) (StackResponse, error) {
	result, err := s.config.DownRegisteredResolved(ctx, request.Name, vmstack.DownOptions{Force: request.Force, RemoveVolumes: request.Volumes})
	return StackResponse{Result: result}, err
}

func (s stackApplication) checkMachineHealth(ctx context.Context, machine domain.Machine) (StackMachineStatus, error) {
	result := StackMachineStatus{Machine: machine}
	if machine.State != domain.MachineRunning {
		result.Health = string(machine.State)
		result.Detail = "QEMU is not running"
		return result, nil
	}
	if machine.Probes == nil || machine.Probes.Health == nil {
		result.Health = string(domain.ProbeUnknown)
		result.Detail = "no health probe registered"
		return result, nil
	}
	if s.config.ObserveHealth == nil {
		result.Health = string(domain.ProbeUnavailable)
		result.Detail = "probe runner is unavailable"
		return result, nil
	}
	observation, err := s.config.ObserveHealth(ctx, context.WithoutCancel(ctx), machine, false)
	result.Health = string(observation.Status)
	result.Detail = observation.Detail
	return result, err
}

func (s stackApplication) stop(ctx context.Context, config vmstack.Config, targets []string) (StackResponse, error) {
	if err := config.RequireRuntimeSupport("stop"); err != nil {
		return StackResponse{}, err
	}
	result, err := s.config.StopResolved(ctx, config, targets)
	return StackResponse{Result: result}, err
}

func (s stackApplication) down(ctx context.Context, config vmstack.Config, options vmstack.DownOptions) (StackResponse, error) {
	if err := config.RequireRuntimeSupport("down"); err != nil {
		return StackResponse{}, err
	}
	result, err := s.config.DownResolved(ctx, config, options)
	return StackResponse{Result: result}, err
}

func (s stackApplication) prepareDevices(ctx context.Context, config vmstack.Config, preview ...bool) (map[string]domain.VirtualDevice, error) {
	result := make(map[string]domain.VirtualDevice)
	if len(config.Devices) == 0 {
		return result, nil
	}
	if s.config.Devices == nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack device management is unavailable"}
	}
	order, err := config.ResourceOrder()
	if err != nil {
		return nil, err
	}
	for _, resource := range order {
		if resource.Kind == "device" {
			declaration := config.Devices[resource.Name]
			var d domain.VirtualDevice
			var err error
			if len(preview) != 0 && preview[0] {
				if declaration.Image != "" {
					d, err = s.config.Devices.PlanImage(ctx, config.Name, resource.Name, declaration.Image, declaration.Parameters)
				} else {
					d, err = s.config.Devices.PlanBuild(ctx, config.Name, resource.Name, declaration.Build, declaration.Parameters)
				}
			} else if declaration.Image != "" {
				d, err = s.config.Devices.PrepareImage(ctx, config.Name, resource.Name, declaration.Image, declaration.Parameters)
			} else {
				d, err = s.config.Devices.PrepareBuild(ctx, config.Name, resource.Name, declaration.Build, declaration.Parameters)
			}
			if err != nil {
				return nil, err
			}
			result[resource.Name] = d
		}
	}
	// Image descriptors become available only after package resolution. Reject
	// missing ports here so neither build nor up can silently omit a binding.
	for _, machine := range vmstack.SortedKeys(config.VMs) {
		for _, binding := range vmstack.SortedKeys(config.VMs[machine].Devices) {
			a := config.VMs[machine].Devices[binding]
			if _, declared := result[a.Source].Descriptor.Ports[a.Port]; !declared {
				return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device binding references an unknown port", Fields: []diagnostic.Field{{Label: "VM", Value: machine}, {Label: "device", Value: a.Source}, {Label: "port", Value: a.Port}}, Hint: "use a port declared by the device"}
			}
		}
	}
	return result, nil
}

func (s stackApplication) prepareFirmwareBuild(ctx context.Context, request StackBuildRequest) error {
	var existing []domain.Machine
	needed := false
	for _, vm := range request.Config.VMs {
		if vm.FirmwareImage != nil {
			needed = true
		}
	}
	if !needed {
		return nil
	}
	if s.config.ListMachines != nil {
		var err error
		existing, err = s.config.ListMachines(ctx)
		if err != nil {
			return err
		}
	}
	for _, name := range vmstack.SortedKeys(request.Config.VMs) {
		vm := request.Config.VMs[name]
		if vm.FirmwareImage == nil {
			continue
		}
		if len(request.Targets) != 0 && !slices.Contains(request.Targets, name) && !slices.Contains(request.Targets, vm.Image) {
			continue
		}
		host := s.config.HostArchitecture
		if host == "" {
			host = "x86_64"
		}
		arch, err := architecture.Resolve(vm.WithBoardDefaults().Arch, host)
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "firmware guest architecture is invalid", Cause: err}
		}
		digest := ""
		for _, m := range existing {
			if m.Stack == request.Config.Name && m.Name == name && m.FirmwareImage == vm.FirmwareImage.Image {
				digest = m.FirmwareDigest
				break
			}
		}
		if _, err := s.config.FirmwarePackages.PrepareRequested(ctx, vm.FirmwareImage.Image, digest, arch, vm.MachineType); err != nil {
			return err
		}
	}
	return nil
}
