// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package app composes scoped application services independently from command
// syntax and presentation adapters.
package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/clients/stackregistry"
	"github.com/NVIDIA/vmctl/internal/commandlog"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	vmmedia "github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/pairing"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/stackbundle"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
	"github.com/google/go-containerregistry/pkg/authn"
)

// NewRuntimeFactory returns a factory that opens a store and composes the
// application services for one explicit scope.
func NewRuntimeFactory(dependencies RuntimeDependencies) RuntimeFactory {
	return func(ctx context.Context, scope Scope) (Runtime, error) {
		if err := ctx.Err(); err != nil {
			return Runtime{}, err
		}
		config := normalizedVMDConfig(scope.VMDConfig)
		if err := config.Validate(); err != nil {
			return Runtime{}, err
		}
		scope.VMDConfig = config
		var hostService HostService
		if dependencies.Host != nil {
			hostService = dependencies.Host(scope)
		}
		var daemonService DaemonService
		if dependencies.Daemon != nil {
			daemonService = dependencies.Daemon(scope)
		}
		vsockService := NewVsockService(dependencies.DialVsock, config)
		if scope.ProcessOnly {
			return Runtime{VMDConfig: config, Host: hostService, Daemon: daemonService, Vsock: vsockService, Close: func() error { return nil }}, nil
		}
		if strings.TrimSpace(scope.StateDir) == "" {
			return Runtime{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "application runtime state directory is required",
				Fields: []diagnostic.Field{{Label: "expected value", Value: "a non-empty state directory path"}},
			}
		}
		var store *state.Store
		var closeStore func() error
		var err error
		if dependencies.OpenStore != nil {
			store, closeStore, err = dependencies.OpenStore(scope.StateDir, config)
		} else {
			store, err = state.New(scope.StateDir, config)
			if store != nil {
				closeStore = store.Close
			}
		}
		if err != nil {
			return Runtime{}, err
		}
		resolveManagedSSHPublicKey := func(ctx context.Context) (string, error) {
			key, err := store.DefaultKey(ctx)
			if err != nil {
				return "", err
			}
			return key.PublicKey()
		}
		var networkRuntime NetworkRuntime
		if dependencies.Network != nil {
			networkRuntime = dependencies.Network(store)
		}
		networkManager := networkRuntime.Attachments
		deviceService := &device.Service{Store: store}
		devicePackages, err := devicepackage.New(store, config.Compression)
		if err != nil {
			return Runtime{}, errors.Join(err, closeStore())
		}
		firmwarePackages, err := firmwarepackage.New(store)
		if err != nil {
			return Runtime{}, errors.Join(err, closeStore())
		}
		deviceService.Packages = devicePackages
		mediaResourceService := vmmedia.NewService(store)
		resourceService := newMachineResources(store, dependencies.Disk, dependencies.Backend, networkManager, config, deviceService, dependencies.QEMUVersion, firmwarePackages, mediaResourceService, scope.Emit)
		var waitReady WaitMachineReady
		if dependencies.Readiness != nil {
			waitReady = dependencies.Readiness(store, scope.Emit)
		}
		var observeHealth ObserveMachineHealth
		if dependencies.Health != nil {
			observeHealth = dependencies.Health(store, scope.Emit)
		}
		imageBuilder := dependencies.ImageBuilder
		if dependencies.ImageBuilderFactory != nil {
			imageBuilder = dependencies.ImageBuilderFactory(scope)
		}
		imageResourceService := vmimage.NewImageService(store, resourceService, imageBuilder, config)
		if dependencies.ImageDisks != nil {
			imageResourceService.Disks = dependencies.ImageDisks
		}
		imageResourceService.Capturer, _ = dependencies.Backend.(vmimage.DiskCapturer)
		registryCredentials := ociregistry.NewCredentialService()
		registryTransfer := ociregistry.NewTransferService(store.Dir(), imageResourceService, config)
		networkResourceService := network.NewNetworkService(store, networkManager)
		volumeResourceService := vmvolume.NewService(store)
		networkExportService := network.NewExportService(store, networkRuntime.Exports)
		networkLinkService := network.NewLinkService(store, networkRuntime.Links, networkExportService)
		networkObservationService := network.NewObservationService(store, networkRuntime.Exports, config)
		pairingResourceService := pairing.NewService(store, networkRuntime.Pairs, config)
		pairingResourceService.EndpointCheck = dependencies.PairEndpointCheck
		var openConsole OpenResolvedMachineConsole
		if dependencies.Console != nil {
			openConsole = dependencies.Console.OpenConsole
		} else if console, ok := dependencies.Backend.(backend.ConsoleOpener); ok {
			openConsole = console.OpenConsole
		}
		var connectConsole ConnectResolvedMachineConsole
		if dependencies.InteractiveConsole != nil {
			connectConsole = dependencies.InteractiveConsole.ConnectConsole
		} else if console, ok := dependencies.Backend.(backend.ConsoleConnector); ok {
			connectConsole = console.ConnectConsole
		}
		var prepareShell PrepareResolvedMachineShell
		if dependencies.Shell != nil {
			prepareShell = dependencies.Shell(store)
		}
		var copyFiles CopyResolvedMachineFiles
		if dependencies.Copy != nil {
			copyFiles = dependencies.Copy(store, scope)
		}
		var retryCounts func() map[string]int
		if scope.DaemonRequest && dependencies.MachineRetryCounts != nil {
			retryCounts = func() map[string]int { return dependencies.MachineRetryCounts(store.Dir()) }
		}
		var activeMachineDone func(string) <-chan struct{}
		if scope.DaemonRequest && dependencies.ActiveMachineDone != nil {
			activeMachineDone = func(id string) <-chan struct{} { return dependencies.ActiveMachineDone(store.Dir(), id) }
		}
		var requestReconcile func(string)
		if scope.DaemonRequest && dependencies.RequestMachineReconcile != nil {
			requestReconcile = func(id string) { dependencies.RequestMachineReconcile(store.Dir(), config, id) }
		}
		machines := NewMachineService(MachineServiceConfig{
			ActiveMachineDone:  activeMachineDone,
			MachineRetryCounts: retryCounts,
			VMDConfig:          config,
			ResolveImage:       store.ResolveImage,
			ResolveMachine:     store.Resolve,
			Wait:               store.WaitMachine,
			ResolveNetwork: func(ctx context.Context, name string) (domain.Network, error) {
				return network.Resolve(ctx, store, name)
			},
			CreateResolved:  resourceService.Create,
			SetMachineType:  resourceService.SetMachineType,
			ListResolved:    store.List,
			ObserveDisk:     dependencies.ObserveDisk,
			CloneResolved:   resourceService.Clone,
			StartResolved:   resourceService.Start,
			StopResolved:    resourceService.Stop,
			RestartResolved: resourceService.Restart,
			KillResolved: func(ctx context.Context, target string) (domain.Machine, error) {
				return resourceService.KillAndWait(ctx, target, requestReconcile)
			},
			FreezeResolved:            resourceService.Freeze,
			UnfreezeResolved:          resourceService.Unfreeze,
			DestroyResolved:           resourceService.Destroy,
			PublishResolved:           resourceService.Publish,
			UnpublishResolved:         resourceService.Unpublish,
			ListPublicationsResolved:  resourceService.ListPublications,
			WaitReady:                 waitReady,
			ObserveHealth:             observeHealth,
			OpenConsole:               openConsole,
			ConnectConsole:            connectConsole,
			PrepareShell:              prepareShell,
			CopyFilesResolved:         copyFiles,
			AttachNetworkResolved:     resourceService.AttachNetwork,
			DetachNetworkResolved:     resourceService.DetachNetwork,
			DetachConfigDriveResolved: resourceService.DetachConfigDrive,
			Emit:                      scope.Emit,

			HostArchitecture:           dependencies.HostArchitecture,
			AllowReadinessWithoutProbe: dependencies.AllowReadinessWithoutProbe,
			NewID:                      dependencies.NewID,
			Now:                        dependencies.Now,
			ManagedSSHPublicKey:        resolveManagedSSHPublicKey,
		})
		images := NewImageService(ImageServiceConfig{
			VMDConfig:       config,
			CaptureResolved: imageResourceService.Capture,
			BuildResolved:   imageResourceService.Build,
			TagResolved:     imageResourceService.Tag,
			ListResolved:    store.ListImages,
			Resolve:         store.ResolveImage,
			ResolveChain:    store.ResolveImageChain,
			DeleteResolved:  imageResourceService.Delete,
			PruneResolved:   imageResourceService.Prune,
			ExportResolved:  imageResourceService.Export,
			ImportResolved:  imageResourceService.Import,
			LoginResolved:   registryCredentials.Login,
			LogoutResolved:  registryCredentials.Logout,
			PushResolved:    registryTransfer.Push,
			PullResolved:    registryTransfer.Pull,
			InspectResolved: registryTransfer.Inspect,
			Emit:            scope.Emit,
		})
		system := NewSystemService(SystemServiceConfig{
			VMDConfig:   config,
			PruneImages: imageResourceService.PruneUnused,
			PruneFailureBundles: func(ctx context.Context) ([]string, error) {
				return commandlog.PruneFailureBundles(ctx, filepath.Join(store.Dir(), "failures", "image-build"))
			},
		})
		networks := NewNetworkService(NetworkServiceConfig{
			VMDConfig:       config,
			CreateResolved:  networkResourceService.Create,
			DestroyResolved: networkResourceService.Destroy,
			Resolve: func(ctx context.Context, target string) (domain.Network, error) {
				return network.Resolve(ctx, store, target)
			},
			ListObserved:          networkObservationService.List,
			InspectObserved:       networkObservationService.Inspect,
			ReconcileObserved:     networkObservationService.Reconcile,
			ReconcileMachine:      resourceService.ReconcileNetworkAttachments,
			ExportResolved:        networkExportService.Export,
			UnexportResolved:      networkExportService.Unexport,
			CreateLinkResolved:    networkLinkService.Create,
			ListLinksResolved:     networkLinkService.List,
			InspectLinkResolved:   networkLinkService.Inspect,
			ReconcileLinkResolved: networkLinkService.Reconcile,
			RemoveLinkResolved:    networkLinkService.Remove,
		})
		volumes := NewVolumeService(VolumeServiceConfig{
			ListResolved: store.ListVolumes, Resolve: store.ResolveVolume,
			DestroyResolved: volumeResourceService.Destroy,
		})
		pairs := NewPairingService(PairingServiceConfig{
			VMDConfig: config,
			ResolveNetwork: func(ctx context.Context, target string) (domain.Network, error) {
				return network.Resolve(ctx, store, target)
			},
			ResolvePair:       store.NetworkPair,
			OfferResolved:     pairingResourceService.Offer,
			AcceptResolved:    pairingResourceService.Accept,
			CompleteResolved:  pairingResourceService.Complete,
			ListResolved:      pairingResourceService.List,
			InspectResolved:   pairingResourceService.Inspect,
			HintResolved:      pairingResourceService.Hint,
			ReconcileResolved: pairingResourceService.Reconcile,
			CancelResolved:    pairingResourceService.Cancel,
			RemoveResolved:    pairingResourceService.Remove,
			DiscoverEndpoints: dependencies.PairEndpoints,
		})
		completion := NewCompletionService(CompletionServiceConfig{
			ListMachines: store.List, ListImages: store.ListImages, ListNetworks: store.ListNetworks,
		})
		stackRuntime := NewStackRuntime(StackRuntimeConfig{
			VMDConfig:              config,
			Store:                  store,
			CreateNetwork:          networkResourceService.Create,
			DestroyNetwork:         networkResourceService.Destroy,
			EnsureVolume:           volumeResourceService.Ensure,
			DestroyVolume:          volumeResourceService.Destroy,
			PreflightNetworkLink:   networkLinkService.Preflight,
			CreateNetworkLink:      networkLinkService.CreateOwned,
			RemoveNetworkLink:      networkLinkService.RemoveOwned,
			CreateMachine:          resourceService.Create,
			ConfigurePowerBinding:  mediaResourceService.ConfigurePowerBinding,
			AttachMachineNetwork:   resourceService.AttachStackNetwork,
			UpdateMachineBootOrder: resourceService.UpdateStackBootOrder,
			UpdateMachineResources: resourceService.UpdateStackResources,
			UpdateMachineNetworks:  resourceService.UpdateStackNetworks,
			UpdateMachineHardware:  resourceService.UpdateStackHardware,
			StartMachine:           resourceService.Start,
			StopMachine:            resourceService.Stop,
			KillMachine:            resourceService.Kill,
			DestroyMachine:         resourceService.Destroy,
			WaitReady:              waitReady,
			ExportObserver:         networkRuntime.Exports,
			Emit:                   scope.Emit,
		})
		stackResourceService := vmstack.NewStackService(store, stackRuntime)
		stackResourceService.RemoveDevice = deviceService.Remove
		var resolvePlatform func(context.Context, domain.RequestedPlatform, *domain.QEMURuntime) (domain.ResolvedPlatform, error)
		if resolver, ok := dependencies.Backend.(interface {
			ResolvePlatform(context.Context, domain.RequestedPlatform, *domain.QEMURuntime) (domain.ResolvedPlatform, error)
		}); ok {
			resolvePlatform = resolver.ResolvePlatform
		}
		stacks := NewStackService(StackServiceConfig{
			ResolvePlatform:           resolvePlatform,
			StackSSHKey:               store.PrepareStackKey,
			StackSSHIdentity:          store.StackSSHIdentity,
			Devices:                   deviceService,
			FirmwarePackages:          firmwarePackages,
			VMDConfig:                 config,
			ResolveUpResolved:         stackResourceService.ResolveUp,
			UpResolved:                stackResourceService.Up,
			ListDeploymentsResolved:   stackResourceService.ListDeployments,
			InspectDeploymentResolved: stackResourceService.InspectDeployment,
			DownRegisteredResolved:    stackResourceService.DownRegistered,
			StopResolved:              stackResourceService.Stop,
			DownResolved:              stackResourceService.Down,
			BuildImage:                images.Build,
			PushImage:                 images.Push,
			PullImage:                 images.Pull,
			ResolveImage:              store.ResolveImage,
			ResolveNetwork: func(ctx context.Context, target string) (domain.Network, error) {
				return network.Resolve(ctx, store, target)
			},
			ListMachines:  store.List,
			ObserveHealth: observeHealth,

			LookupEnv:                  environmentLookup(scope.Environment),
			HostArchitecture:           dependencies.HostArchitecture,
			AllowReadinessWithoutProbe: dependencies.AllowReadinessWithoutProbe,
			ManagedSSHPublicKey:        resolveManagedSSHPublicKey,
		})
		credentials, err := ociregistry.DefaultCredentialStore()
		if err != nil {
			return Runtime{}, errors.Join(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack registry credentials cannot be located", Cause: err}, closeStore())
		}
		stackRegistry := stackregistry.Client{Compression: config.Compression, Keychain: ociregistry.StoreKeychain{Store: credentials, Fallback: authn.DefaultKeychain}}
		stacks.PushBundle = stackRegistry.Push
		stacks.PullBundle = stackRegistry.Pull
		if checkpointRuntime, ok := dependencies.Backend.(stackbundle.Runtime); ok {
			bundles := stackbundle.Service{ResolveFirmwarePackage: firmwarePackages.Prepare, ResolveDevicePackage: devicePackages.Resolve, MigrationBandwidthMiB: config.SnapshotMigrationBandwidthMiB, CaptureWorkers: config.SnapshotCaptureWorkers, Compression: config.Compression, Store: store, Runtime: checkpointRuntime, WithFrozen: resourceService.WithFrozenMachines, WithClaims: resourceService.WithMachineClaims, RestoreMachine: resourceService.RestoreFrozen, UnfreezeMachine: resourceService.Unfreeze}
			stacks.RepairCheckpoint = bundles.RepairCheckpoint
			stacks.Relayer = bundles.Relayer
			stacks.FreezeProtected = bundles.FreezeProtected
			stacks.RestoreProtected = bundles.RestoreProtected
			stacks.Freeze = bundles.Freeze
			stacks.Restore = bundles.Restore
		}

		requestRecovery := requestRecovery{daemonManaged: scope.DaemonRequest, linkNetwork: networkLinkService.ResolveNetwork, store: store, recoverMachine: resourceService.Recover, media: mediaResourceService, stacks: stackResourceService, devices: deviceService, timeout: config.ReconciliationTimeout}
		if dependencies.MachineRecovery != nil {
			requestRecovery.recoverMachine = dependencies.MachineRecovery(store)
		}
		if dependencies.ValidateNetworkAnchor != nil {
			requestRecovery.validateAnchor = dependencies.ValidateNetworkAnchor(store)
		}
		if dependencies.ReconcileNetworkAnchor != nil {
			requestRecovery.anchor = dependencies.ReconcileNetworkAnchor(store)
		}
		machines.Create = withRequestRecovery(requestRecovery, machines.Create)
		machines.Run = withRequestRecovery(requestRecovery, machines.Run)
		machines.List = withRequestObservation(requestRecovery, machines.List)
		machines.Inspect = withRequestRecoveryPolicy(requestRecovery, machines.Inspect, true)
		machines.Clone = withRequestRecovery(requestRecovery, machines.Clone)
		machines.Start = withRequestRecovery(requestRecovery, machines.Start)
		machines.Stop = withRequestRecovery(requestRecovery, machines.Stop)
		machines.Restart = withRequestRecovery(requestRecovery, machines.Restart)
		machines.Kill = withRequestRecoveryPolicy(requestRecovery, machines.Kill, true)
		machines.Freeze = withRequestRecovery(requestRecovery, machines.Freeze)
		machines.Unfreeze = withRequestRecovery(requestRecovery, machines.Unfreeze)
		machines.Destroy = withRequestRecovery(requestRecovery, machines.Destroy)
		machines.Publish = withRequestRecovery(requestRecovery, machines.Publish)
		machines.Unpublish = withRequestRecovery(requestRecovery, machines.Unpublish)
		machines.ListPublications = withRequestObservation(requestRecovery, machines.ListPublications)
		machines.Health = withRequestObservation(requestRecovery, machines.Health)
		machines.Logs = withRequestRecoveryPolicy(requestRecovery, machines.Logs, true)
		machines.Console = withRequestRecovery(requestRecovery, machines.Console)
		machines.Shell = withRequestRecovery(requestRecovery, machines.Shell)
		machines.AttachNetwork = withRequestRecovery(requestRecovery, machines.AttachNetwork)
		machines.DetachNetwork = withRequestRecovery(requestRecovery, machines.DetachNetwork)
		machines.DetachConfigDrive = withRequestRecovery(requestRecovery, machines.DetachConfigDrive)
		setMachineType := machines.SetMachineType
		machines.SetMachineType = func(ctx context.Context, target, machineType string) (domain.Machine, error) {
			if err := requestRecovery.before(ctx, recoveryTargets{machines: []string{target}}); err != nil {
				return domain.Machine{}, err
			}
			return setMachineType(ctx, target, machineType)
		}
		images.Capture = withRequestRecovery(requestRecovery, images.Capture)
		images.Build = withRequestRecovery(requestRecovery, images.Build)
		images.Tag = withRequestRecovery(requestRecovery, images.Tag)
		images.List = withRequestObservation(requestRecovery, images.List)
		images.Layers = withRequestRecovery(requestRecovery, images.Layers)
		images.Delete = withRequestRecovery(requestRecovery, images.Delete)
		images.Prune = withRequestRecovery(requestRecovery, images.Prune)
		images.Export = withRequestRecovery(requestRecovery, images.Export)
		images.Import = withRequestRecovery(requestRecovery, images.Import)
		images.Login = withRequestRecovery(requestRecovery, images.Login)
		images.Logout = withRequestRecovery(requestRecovery, images.Logout)
		images.Push = withRequestRecovery(requestRecovery, images.Push)
		images.Pull = withRequestRecovery(requestRecovery, images.Pull)
		images.Inspect = withRequestRecovery(requestRecovery, images.Inspect)
		networks.Create = withRequestRecovery(requestRecovery, networks.Create)
		networks.List = withRequestObservation(requestRecovery, networks.List)
		networks.Inspect = withRequestObservation(requestRecovery, networks.Inspect)
		networks.Destroy = withRequestRecovery(requestRecovery, networks.Destroy)
		networks.Export = withRequestRecovery(requestRecovery, networks.Export)
		networks.Unexport = withRequestRecovery(requestRecovery, networks.Unexport)
		networks.Reconcile = withRequestRecovery(requestRecovery, networks.Reconcile)
		networks.Links.Create = withRequestRecovery(requestRecovery, networks.Links.Create)
		networks.Links.List = withRequestObservation(requestRecovery, networks.Links.List)
		networks.Links.Inspect = withRequestObservation(requestRecovery, networks.Links.Inspect)
		networks.Links.Reconcile = withRequestRecovery(requestRecovery, networks.Links.Reconcile)
		networks.Links.Remove = withRequestRecovery(requestRecovery, networks.Links.Remove)
		volumes.List = withRequestObservation(requestRecovery, volumes.List)
		volumes.Inspect = withRequestObservation(requestRecovery, volumes.Inspect)
		volumes.Remove = withRequestRecovery(requestRecovery, volumes.Remove)
		stacks.Build = withRequestRecovery(requestRecovery, stacks.Build)
		stacks.Push = withRequestRecovery(requestRecovery, stacks.Push)
		stacks.Pull = withRequestRecovery(requestRecovery, stacks.Pull)
		stacks.PrepareUp = withRequestRecovery(requestRecovery, stacks.PrepareUp)
		stacks.Up = withRequestRecovery(requestRecovery, stacks.Up)
		stacks.List = withRequestObservation(requestRecovery, stacks.List)
		stacks.ListDeployments = withRequestObservation(requestRecovery, stacks.ListDeployments)
		stacks.Inspect = withRequestRecoveryPolicy(requestRecovery, stacks.Inspect, true)
		system.Prune = withRequestRecovery(requestRecovery, system.Prune)

		copyFilesRequest := machines.CopyFiles
		machines.CopyFiles = func(ctx context.Context, request CopyMachineFilesRequest) error {
			if err := requestRecovery.before(ctx, requestTargets(request)); err != nil {
				return err
			}
			return copyFilesRequest(ctx, request)
		}
		stopStack := stacks.Stop
		stacks.Stop = func(ctx context.Context, config vmstack.Config, targets []string) (StackResponse, error) {
			selected, err := stackResourceService.ResolveStopMachines(ctx, config, targets)
			if err != nil {
				return StackResponse{}, err
			}
			ids := make([]string, 0, len(selected))
			for _, machine := range selected {
				ids = append(ids, machine.ID)
			}
			if err := requestRecovery.before(ctx, recoveryTargets{machines: ids, exact: true}); err != nil {
				return StackResponse{}, err
			}
			return stopStack(context.WithValue(ctx, requestRecoveryDone{}, true), config, targets)
		}
		downStack := stacks.Down
		stacks.Down = func(ctx context.Context, config vmstack.Config, options vmstack.DownOptions) (StackResponse, error) {
			if err := requestRecovery.before(ctx, recoveryTargets{stack: config.Name, skipTargetRecovery: true}); err != nil {
				return StackResponse{}, err
			}
			return downStack(context.WithValue(ctx, requestRecoveryDone{}, true), config, options)
		}

		downRegisteredStack := stacks.DownRegistered
		stacks.DownRegistered = func(ctx context.Context, request StackTargetRequest) (StackResponse, error) {
			if err := requestRecovery.before(ctx, recoveryTargets{stack: request.Name, skipTargetRecovery: true}); err != nil {
				return StackResponse{}, err
			}
			return downRegisteredStack(context.WithValue(ctx, requestRecoveryDone{}, true), request)
		}
		return Runtime{bootDeviceMedia: resourceService.BootDeviceMedia, useDeviceMachine: resourceService.UseDeviceMachine, deviceConsole: connectConsole, machinePower: resourceService, ensureDeviceOn: resourceService.EnsureDeviceOn, StateDir: store.Dir(), VMDConfig: config, Machines: machines, Images: images, System: system, Networks: networks, Volumes: volumes, Devices: deviceService, DevicePackages: devicePackages, FirmwarePackages: firmwarePackages, Pairing: pairs, Stacks: stacks, Host: hostService, Daemon: daemonService, Completion: completion, Vsock: vsockService, Close: closeStore}, nil
	}
}

func environmentLookup(environment []string) func(string) (string, bool) {
	if environment == nil {
		return os.LookupEnv
	}
	return func(name string) (string, bool) {
		prefix := name + "="
		for index := len(environment) - 1; index >= 0; index-- {
			if strings.HasPrefix(environment[index], prefix) {
				return strings.TrimPrefix(environment[index], prefix), true
			}
		}
		return "", false
	}
}

func normalizedVMDConfig(config vmdconfig.VMDConfig) vmdconfig.VMDConfig {
	if config == (vmdconfig.VMDConfig{}) {
		return vmdconfig.Default()
	}
	return config
}
