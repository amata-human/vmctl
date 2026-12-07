// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	vmbuild "github.com/NVIDIA/vmctl/internal/build"
	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	toolpacker "github.com/NVIDIA/vmctl/internal/clients/packer"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	toolqemuimg "github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	toolsystemd "github.com/NVIDIA/vmctl/internal/clients/systemd"
	toolwireguard "github.com/NVIDIA/vmctl/internal/clients/wireguard"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/disk"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	"github.com/NVIDIA/vmctl/internal/host"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/logging"
	vmmedia "github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/pairing"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
	"github.com/NVIDIA/vmctl/internal/vsock"
)

// NewLiveRuntimeFactory composes the production machine application service.
func NewLiveRuntimeFactory(configs ...vmdconfig.VMDConfig) RuntimeFactory {
	return NewLiveRuntimeFactoryWithCommandRunner(nil, configs...)
}

// NewLiveRuntimeFactoryWithCommandRunner composes the production application
// service and installs the daemon's in-process CLI runner.
func NewLiveRuntimeFactoryWithCommandRunner(runner vmd.CommandRunner, configs ...vmdconfig.VMDConfig) RuntimeFactory {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	qemu := qemubackend.New(defaultQEMURuntimeDir(), config)
	stores := state.NewSharedStores()
	disks := disk.NewCloner(toolqemuimg.NewLive())
	vsockDialer := vsock.Dialer{}
	var monitor *reconcile.RuntimeExitMonitor
	var background *reconcile.BackgroundService
	openReconcileRuntime := func(directory string, directoryConfig vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
		if err := validateStartupState(directory); err != nil {
			return reconcile.StartupRuntime{}, err
		}
		store, release, err := stores.Open(directory, directoryConfig)
		if err != nil {
			return reconcile.StartupRuntime{}, err
		}
		logger, err := logging.New(os.Stderr, directoryConfig.LogLevel)
		if err != nil {
			return reconcile.StartupRuntime{}, errors.Join(err, release())
		}
		ip := toolip.NewLive(directoryConfig)
		networks := network.NewRuntimeServicesWithClients(store, ip, toolwireguard.NewLive(ip))
		mediaService := vmmedia.NewService(store)
		packages, err := devicepackage.New(store)
		if err != nil {
			return reconcile.StartupRuntime{}, errors.Join(err, release())
		}
		devices := device.Service{Store: store, Packages: packages}
		firmwarePackages, err := firmwarepackage.New(store)
		if err != nil {
			return reconcile.StartupRuntime{}, errors.Join(err, release())
		}
		resources := newMachineResources(store, nil, qemu, networks.Attachments, directoryConfig, &devices, qemu.Version, firmwarePackages, mediaService, nil)
		anchors := reconcile.AnchorReconciler{Store: store, IP: ip}
		volumes := vmvolume.NewService(store)
		networkResources := network.NewNetworkService(store, networks.Attachments)
		exports := network.NewExportService(store, networks.Exports)
		links := network.NewLinkService(store, networks.Links, exports)
		stackRuntime := NewStackRuntime(StackRuntimeConfig{
			VMDConfig: directoryConfig, Store: store,
			StopMachine: resources.Stop, KillMachine: resources.Kill, DestroyMachine: resources.Destroy,
			DestroyVolume: volumes.Destroy, DestroyNetwork: networkResources.Destroy, RemoveNetworkLink: links.RemoveOwned,
		})
		stacks := vmstack.NewStackService(store, stackRuntime)
		stacks.RemoveDevice = devices.Remove
		return reconcile.StartupRuntime{
			Reconcile: func(ctx context.Context) error {
				if monitor != nil {
					defer monitor.Refresh(directory, directoryConfig)
				}
				ctx = logging.WithLogger(ctx, logger)
				return reconcileRuntimePhases(ctx, mediaService.Reconcile, stacks.Reconcile, devices.Reconcile, func(ctx context.Context) error {
					return reconcileMachineDependencies(ctx, func(ctx context.Context) error {
						ids, err := store.MachineReconcileKeys(ctx)
						if err != nil {
							return err
						}
						return background.CheckMachines(ctx, store.Dir(), directoryConfig, ids)
					}, anchors.Reconcile)
				})
			},
			ReconcileMachine: func(ctx context.Context, machineID string) error {
				if monitor != nil {
					defer monitor.Refresh(directory, directoryConfig)
				}
				return resources.RecoverScheduled(logging.WithLogger(ctx, logger), machineID)
			},
			Close: release,
		}, nil
	}
	background = reconcile.NewBackgroundService(openReconcileRuntime)
	stores.RequestMachineReconcile = background.RequestMachine
	monitor = reconcile.NewRuntimeExitMonitor(stores.Open, background.Request)
	monitor.RequestMachineReconcile = background.RequestMachine
	var factory RuntimeFactory
	factory = NewRuntimeFactory(RuntimeDependencies{
		ActiveMachineDone:       background.ActiveMachineDone,
		MachineRetryCounts:      background.MachineRetryCounts,
		RequestMachineReconcile: background.RequestMachine,
		OpenStore:               stores.Open,
		ValidateNetworkAnchor: func(store *state.Store) func(context.Context, string) error {
			return (reconcile.AnchorReconciler{Store: store, IP: toolip.NewLive(config)}).ValidateNetwork
		},
		ReconcileNetworkAnchor: func(store *state.Store) func(context.Context, string) error {
			return (reconcile.AnchorReconciler{Store: store, IP: toolip.NewLive(config)}).ReconcileNetwork
		},
		Backend:     qemu,
		QEMUVersion: qemu.Version,
		Disk:        disks,
		ObserveDisk: disks.Observe,
		Network: func(store *state.Store) NetworkRuntime {
			services := network.NewRuntimeServices(store, config)
			return NetworkRuntime{Attachments: services.Attachments, Exports: services.Exports, Links: services.Links, Pairs: services.Pairs}
		},

		Readiness: newProbeReadinessFactory(vsock.Dialer{}),
		Health:    newProbeHealthFactory(vsock.Dialer{}),
		Shell:     newLiveShellFactory(),
		Copy:      newLiveCopyFactory(),
		ImageBuilderFactory: func(scope Scope) vmimage.Builder {
			return vmbuild.NewPackerWithClient(toolpacker.NewLive(scope.Stdout, scope.Stderr))
		},
		PairEndpoints:     pairing.HostEndpointDiscoverer{}.Discover,
		PairEndpointCheck: pairing.HostEndpointAvailabilityChecker{},
		Host: func(scope Scope) HostService {
			setup := host.NewSetupManager(scope.Stdout, scope.Stderr)
			setup.NativeQEMUSourceSHA256 = scope.VMDConfig.NativeQEMUSourceSHA256
			setup.NativeQEMUQMPSHA256 = scope.VMDConfig.NativeQEMUQMPSHA256
			setup.NativeQEMUSourceURL = scope.VMDConfig.NativeQEMUSourceURL
			setup.NativeQEMUQMPWheelURL = scope.VMDConfig.NativeQEMUQMPWheelURL
			setup.QEMURuntimePath = scope.VMDConfig.QEMURuntimePath
			setup.QEMURuntimeBuildID = scope.VMDConfig.QEMURuntimeBuildID
			setup.QEMUPrebuiltURL = scope.VMDConfig.QEMUPrebuiltURL
			setup.QEMUPrebuiltSHA256 = scope.VMDConfig.QEMUPrebuiltSHA256
			setup.Stdin = scope.Stdin
			readiness := host.NewReadinessService()
			readiness.Inspector.ManagedQEMU = host.QEMUInspector(scope.VMDConfig.QEMURuntimePath, scope.VMDConfig.QEMURuntimeBuildID)
			return NewHostService(HostServiceConfig{
				DependenciesResolved: setup.DependenciesWithNativeDevices,
				BuildQEMU:            setup.BuildQEMU, UseQEMU: setup.UseQEMU,
				SetupResolved:   setup.Setup,
				InspectResolved: readiness.Inspect,
			})
		},
		Daemon: func(scope Scope) DaemonService {
			setup := vmd.NewSetupManager(toolsystemd.NewLive())
			server := vmd.NewServer(scope.Stderr, scope.VMDConfig)
			server.SetCommandRunner(daemonCommandWithRuntimeWatches(runner, monitor.Configure, monitor.Refresh))
			server.SetPowerExecutor(powerExecutor{factory: factory, stderr: os.Stderr, requestMonitor: monitor.Refresh})
			server.SetStorePool(stores)
			server.SetPowerReconcileRequester(background.RequestMachine)
			server.SetLogFile(os.Stderr)
			server.Ready = toolsystemd.NotifyReady
			server.Background = func(ctx context.Context) error {
				return runDaemonBackgroundServices(ctx, background.Run, monitor.Run)
			}
			startup := reconcile.StartupScheduler{
				Registry: server.Registry,
				Request:  background.Request,
			}
			server.Startup = func(ctx context.Context) ([]error, error) {
				report, err := startup.Schedule(ctx)
				return report.Warnings, err
			}
			bindDeviceHost := func(run func(context.Context) error) func(context.Context) error {
				return func(ctx context.Context) error {
					if client, ok := qemu.Client.(*toolqemu.Live); ok {
						client.ObserveBeforeStart = server.ObserveDeviceHost
						defer func() { client.ObserveBeforeStart = nil }()
					}
					return run(ctx)
				}
			}
			return NewDaemonService(DaemonServiceConfig{
				InstallResolved: setup.Install, UninstallResolved: setup.Uninstall,
				ServeResolved: bindDeviceHost(server.Serve), ServeCommandsResolved: bindDeviceHost(server.ServeCommands),
			})
		},
		DialVsock:        vsockDialer.DialContext,
		HostArchitecture: runtime.GOARCH,
	})
	return factory
}

func validateStartupState(directory string) error {
	_, err := os.Lstat(filepath.Join(directory, "state.db"))
	return err
}

func defaultQEMURuntimeDir() string {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		return ""
	}
	return filepath.Join(base, "vm")
}

func runDaemonBackgroundServices(ctx context.Context, services ...func(context.Context) error) error {
	if len(services) == 0 {
		return errors.New("daemon background services are unavailable")
	}
	for _, service := range services {
		if service == nil {
			return errors.New("daemon background service is unavailable")
		}
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		index int
		err   error
	}
	results := make(chan result, len(services))
	for index, service := range services {
		go func(index int, service func(context.Context) error) {
			results <- result{index: index, err: service(serviceCtx)}
		}(index, service)
	}
	completed := make([]bool, len(services))
	var failures []error
	for range services {
		result := <-results
		if completed[result.index] {
			failures = append(failures, fmt.Errorf("daemon background service %d reported completion more than once", result.index))
			continue
		}
		completed[result.index] = true
		if context.Cause(ctx) == nil {
			if result.err == nil {
				result.err = fmt.Errorf("daemon background service %d stopped unexpectedly", result.index)
			}
			cancel()
		}
		if result.err != nil && !errors.Is(result.err, context.Cause(serviceCtx)) {
			failures = append(failures, result.err)
		}
	}
	return errors.Join(failures...)
}

// Machine queries may arrive with the root --state-dir option still in argv.
func isMachineQuery(arguments []string) bool {
	for len(arguments) > 0 {
		arg := arguments[0]
		switch {
		case arguments[0] == "--":
			arguments = arguments[1:]
		case (arg == "--state-dir" || arg == "-state-dir") && len(arguments) >= 2:
			arguments = arguments[2:]
		case strings.HasPrefix(arguments[0], "--state-dir=") || strings.HasPrefix(arguments[0], "-state-dir="):
			arguments = arguments[1:]
		default:
			return arg == "wait" || arg == "ps" || arg == "inspect" || (arg == "machine" && len(arguments) > 1 && (arguments[1] == "wait" || arguments[1] == "list" || arguments[1] == "ls" || arguments[1] == "inspect"))
		}
	}
	return false
}

func daemonCommandWithRuntimeWatches(runner vmd.CommandRunner, configureRuntimeWatches, refreshRuntimeWatches func(string, vmdconfig.VMDConfig)) vmd.CommandRunner {
	if runner == nil {
		return nil
	}
	return func(ctx context.Context, invocation vmd.CommandInvocation) (int, error) {
		if configureRuntimeWatches != nil {
			configureRuntimeWatches(invocation.StateDir, invocation.Configuration)
		}
		if isMachineQuery(invocation.Arguments) {
			return runner(ctx, invocation)
		}
		exitCode, err := runner(ctx, invocation)
		if refreshRuntimeWatches != nil {
			refreshRuntimeWatches(invocation.StateDir, invocation.Configuration)
		}
		return exitCode, err
	}
}

// reconcileRuntimePhases advances independent resource kinds even when an
// earlier phase cannot complete. The background runner owns warning output.
func reconcileRuntimePhases(ctx context.Context, phases ...func(context.Context) error) error {
	var failures []error
	for _, phase := range phases {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := phase(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Anchor cleanup depends on successful machine discovery, unlike independent
// resource recovery phases. An uncertain consumer must retain its namespace.
func reconcileMachineDependencies(ctx context.Context, machines, anchors func(context.Context) error) error {
	if err := machines(ctx); err != nil {
		return err
	}
	return anchors(ctx)
}
