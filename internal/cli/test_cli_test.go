// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	vmbuild "github.com/NVIDIA/vmctl/internal/build"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	toolqemuimg "github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	scpdry "github.com/NVIDIA/vmctl/internal/clients/scp/dryrun"
	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	toolsystemd "github.com/NVIDIA/vmctl/internal/clients/systemd"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/disk"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/host"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/machinecopy"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/pairing"
	vmprobe "github.com/NVIDIA/vmctl/internal/probe"
	"github.com/NVIDIA/vmctl/internal/readiness"
	vmshell "github.com/NVIDIA/vmctl/internal/shell"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vsock"
)

type testCLI struct {
	*CLI
	Store              *state.Store
	Backend            backend.VM
	Console            backend.ConsoleOpener
	InteractiveConsole backend.ConsoleConnector
	Network            vmnetwork.Manager
	NetworkExports     vmnetwork.ExportManager
	NetworkLinks       vmnetwork.LinkManager
	Builder            vmimage.Builder
	ImageDisks         toolqemuimg.Client
	Disk               lifecycle.MachineDisk
	DiskObserver       app.ObserveMachineDisk
	Dialer             readiness.Dialer
	Ready              ReadyWaiter
	Probes             ProbeRunner
	ShellSSH           toolssh.Client
	CopySCP            toolscp.Client
	Reconciler         RuntimeReconciler
	PairRuntime        pairing.Runtime
	PairEndpoints      pairing.EndpointDiscoverer
	PairEndpointCheck  pairing.EndpointAvailabilityChecker
	HostSetup          HostSetupManager
	HostReadiness      HostReadinessInspector
	DaemonSetup        UserDaemonSetupManager
	DaemonServer       UserDaemonServer
	HostArchitecture   string
}

type ReadyWaiter interface {
	Wait(context.Context, domain.Machine) error
}

type ProbeRunner interface {
	Check(context.Context, domain.Machine, string) (domain.ProbeObservation, error)
	Wait(context.Context, domain.Machine, string) (domain.ProbeObservation, error)
}

type RuntimeReconciler interface {
	Reconcile(context.Context) error
}

type runtimeReconcilerFunc func(context.Context) error

func (fn runtimeReconcilerFunc) Reconcile(ctx context.Context) error { return fn(ctx) }

type HostSetupManager interface {
	DependenciesWithNativeDevices(context.Context, bool, bool, bool, bool) error
	Setup(context.Context, host.SetupOptions) error
}

type HostReadinessInspector interface {
	Inspect(context.Context) (host.ReadinessReport, error)
}

type UserDaemonSetupManager interface {
	Install(context.Context) (vmd.SetupResult, error)
	Uninstall(context.Context) (vmd.UninstallResult, error)
}

type UserDaemonServer interface {
	Serve(context.Context) error
}

type commandOnlyDaemonServer interface {
	ServeCommands(context.Context) error
}

type testDefaultNetworkManager struct{}

func (testDefaultNetworkManager) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	return domain.NetworkAttachment{}, nil
}

func (testDefaultNetworkManager) Release(context.Context, domain.NetworkAttachment) error { return nil }
func (testDefaultNetworkManager) Destroy(context.Context, domain.Network) error           { return nil }

var defaultTestNetworkManager vmnetwork.Manager = testDefaultNetworkManager{}

func newTestCLI(stdout, stderr io.Writer) *testCLI {
	runtimeDir := defaultQEMURuntimeDir()
	qemu := qemubackend.NewWithClient(qemudry.New(runtimeDir))
	disks := disk.NewCloner(toolqemuimg.NewLive())
	tracked := New(stdout, stderr)
	c := &testCLI{
		CLI: tracked, Backend: qemu, Console: qemu,
		Network: defaultTestNetworkManager,
		Builder: vmbuild.NewPacker(), Disk: disks, DiskObserver: disks.Observe,
		Dialer: vsock.Dialer{}, ShellSSH: toolssh.NewLive(os.Stdin, tracked.Stdout, tracked.Stderr), CopySCP: scpdry.New(),
		PairEndpoints: pairing.HostEndpointDiscoverer{}, PairEndpointCheck: pairing.HostEndpointAvailabilityChecker{},
		HostSetup: host.NewSetupManager(tracked.Stdout, tracked.Stderr), HostReadiness: host.NewReadinessService(),
		DaemonSetup: vmd.NewSetupManager(toolsystemd.NewLive()), DaemonServer: vmd.NewServer(tracked.Stderr),
		HostArchitecture: "amd64",
	}
	tracked.stateDirectorySelected = func(directory string) error {
		if c.Store != nil && c.Store.Dir() == directory {
			return nil
		}
		store, err := state.New(directory)
		if err != nil {
			return err
		}
		c.Store = store
		return nil
	}
	c.Reconciler = cliRuntimeRecovery{cli: c}

	return c
}

func (c *testCLI) Run(ctx context.Context, arguments []string) int {
	c.CLI.RuntimeFactory = c.runtimeFactory()
	if c.Store != nil && !hasStateDirectoryArgument(arguments) {
		arguments = append([]string{"--state-dir", c.Store.Dir()}, arguments...)
	}
	return c.CLI.Run(ctx, arguments)
}

func (c *testCLI) complete(ctx context.Context, arguments []string) int {
	c.CLI.RuntimeFactory = c.runtimeFactory()
	if c.Store == nil || c.CLI.applicationOpen {
		return c.CLI.complete(ctx, arguments)
	}
	if err := c.CLI.initializeApplicationRuntime(ctx, c.Store.Dir()); err != nil {
		return c.CLI.fail(err)
	}
	defer func() {
		if err := c.CLI.closeApplicationRuntime(); err != nil {
			c.CLI.printError(err)
		}
	}()
	return c.CLI.complete(ctx, arguments)
}

func hasStateDirectoryArgument(arguments []string) bool {
	for _, argument := range arguments {
		if argument == "--state-dir" || strings.HasPrefix(argument, "--state-dir=") {
			return true
		}
	}
	return false
}

func (c *testCLI) runtimeFactory() app.RuntimeFactory {
	return app.NewRuntimeFactory(app.RuntimeDependencies{
		MachineRecovery: func(*state.Store) func(context.Context, string) error {
			return func(ctx context.Context, id string) error {
				// Synthetic runtime fixtures explicitly disable recovery.
				if c.Reconciler == nil {
					return nil
				}
				if exact, ok := c.Reconciler.(interface {
					ReconcileMachine(context.Context, string) error
				}); ok {
					return exact.ReconcileMachine(ctx, id)
				}
				return c.Reconciler.Reconcile(ctx)
			}
		},
		Backend: c.Backend, Console: c.Console, InteractiveConsole: c.InteractiveConsole, Disk: c.Disk, ObserveDisk: c.DiskObserver, ImageBuilder: c.Builder, ImageDisks: c.ImageDisks,
		Network: func(store *state.Store) app.NetworkRuntime {
			services := vmnetwork.NewRuntimeServices(store)
			attachments := c.Network
			if attachments == defaultTestNetworkManager {
				attachments = services.Attachments
			}
			exports, _ := c.Network.(vmnetwork.ExportManager)
			if exports == nil {
				exports = c.NetworkExports
			}
			links := c.NetworkLinks
			if links == nil {
				links = services.Links
			}
			if exports == nil {
				exports = services.Exports
			}
			pairs := c.PairRuntime
			if pairs == nil {
				pairs = services.Pairs
			}
			return app.NetworkRuntime{Attachments: attachments, Exports: exports, Links: links, Pairs: pairs}
		},

		Readiness: func(store *state.Store, emit app.EmitEvent) app.WaitMachineReady {
			if c.Ready != nil {
				return func(waitCtx, _ context.Context, machine domain.Machine) error {
					return c.Ready.Wait(waitCtx, machine)
				}
			}
			runner := c.probeRunner(store, emit)
			if runner == nil {
				return nil
			}
			return func(waitCtx, saveCtx context.Context, machine domain.Machine) error {
				observation, waitErr := runner.Wait(waitCtx, machine, "readiness")
				if saveErr := saveTestObservation(saveCtx, store, machine.ID, observation); saveErr != nil {
					return saveErr
				}
				return waitErr
			}
		},
		Health: func(store *state.Store, emit app.EmitEvent) app.ObserveMachineHealth {
			runner := c.probeRunner(store, emit)
			if runner == nil {
				return nil
			}
			return func(probeCtx, saveCtx context.Context, machine domain.Machine, wait bool) (domain.ProbeObservation, error) {
				var observation domain.ProbeObservation
				var probeErr error
				if wait {
					observation, probeErr = runner.Wait(probeCtx, machine, "health")
				} else {
					observation, probeErr = runner.Check(probeCtx, machine, "health")
				}
				if saveErr := saveTestObservation(saveCtx, store, machine.ID, observation); saveErr != nil {
					if probeErr != nil {
						return observation, diagnostic.WithRelated(probeErr, saveErr)
					}
					return observation, saveErr
				}
				return observation, probeErr
			}
		},
		Shell: func(store *state.Store) app.PrepareResolvedMachineShell {
			return func(ctx context.Context, machine domain.Machine, remoteCommand []string) (app.MachineShellSession, error) {
				sshIdentity, err := store.GuestSSHIdentity(ctx, machine)
				if err != nil {
					return nil, err
				}
				executable, err := os.Executable()
				if err != nil {
					return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable path could not be determined", Hint: "retry using the repository-built vm executable", Cause: err}
				}
				command := append([]string(nil), remoteCommand...)
				return func(sessionCtx context.Context, _ io.Reader, _, _ io.Writer) error {
					client := vmshell.Client{VMExecutable: executable, Identity: sshIdentity, SSH: c.ShellSSH}
					return client.Open(sessionCtx, machine, command)
				}, nil
			}
		},
		Copy: func(store *state.Store, _ app.Scope) app.CopyResolvedMachineFiles {
			return func(ctx context.Context, machine domain.Machine, request machinecopy.Request) error {
				sshIdentity, err := store.GuestSSHIdentity(ctx, machine)
				if err != nil {
					return err
				}
				executable, err := os.Executable()
				if err != nil {
					return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable path could not be determined", Hint: "retry using the repository-built vm executable", Cause: err}
				}
				client := machinecopy.Client{VMExecutable: executable, Identity: sshIdentity, SCP: c.CopySCP}
				return client.Copy(ctx, machine, request)
			}
		},
		PairEndpoints: c.discoverPairEndpoints(), PairEndpointCheck: c.PairEndpointCheck,
		Host: func(app.Scope) app.HostService {
			var dependencies app.RunHostDependencies
			var setup app.RunHostSetup
			if c.HostSetup != nil {
				dependencies, setup = c.HostSetup.DependenciesWithNativeDevices, c.HostSetup.Setup
			}
			var inspect app.RunHostInspection
			if c.HostReadiness != nil {
				inspect = c.HostReadiness.Inspect
			}
			return app.NewHostService(app.HostServiceConfig{DependenciesResolved: dependencies, SetupResolved: setup, InspectResolved: inspect})
		},
		Daemon: func(app.Scope) app.DaemonService {
			var install app.InstallDaemonResolved
			var uninstall app.UninstallDaemonResolved
			if c.DaemonSetup != nil {
				install, uninstall = c.DaemonSetup.Install, c.DaemonSetup.Uninstall
			}
			var serve app.ServeDaemonResolved
			var commands app.ServeDaemonResolved
			if c.DaemonServer != nil {
				serve = c.DaemonServer.Serve
				if commandServer, ok := c.DaemonServer.(commandOnlyDaemonServer); ok {
					commands = commandServer.ServeCommands
				}
			}
			return app.NewDaemonService(app.DaemonServiceConfig{InstallResolved: install, UninstallResolved: uninstall, ServeResolved: serve, ServeCommandsResolved: commands})
		},
		DialVsock: c.dialVsock(), HostArchitecture: c.HostArchitecture,
		AllowReadinessWithoutProbe: c.Ready != nil,
	})
}

func (c *testCLI) probeRunner(store *state.Store, emit app.EmitEvent) ProbeRunner {
	if c.Probes != nil {
		return c.Probes
	}
	runner := defaultProbeRunner(c.Dialer, store.Dir(), func(err error) error {
		if emit == nil {
			return nil
		}
		return emit(context.Background(), app.Event{Kind: app.EventWarning, Err: err})
	})
	return runner
}

func defaultQEMURuntimeDir() string {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		return ""
	}
	return filepath.Join(base, "vm")
}

func defaultProbeRunner(dialer readiness.Dialer, dir string, warn func(error) error) vmprobe.Runner {
	return vmprobe.Runner{Providers: map[string]vmprobe.Provider{
		"ssh":         vmprobe.SSHProvider{Dialer: dialer, StateDir: dir, SSH: toolssh.NewLive(nil, nil, nil)},
		"guest-agent": vmprobe.GuestAgentProvider{},
		"http":        vmprobe.HTTPProvider{Dialer: dialer},
		"cloud-init":  vmprobe.CloudInitProvider{},
	}, Warn: warn}
}

func (c *testCLI) discoverPairEndpoints() app.DiscoverPairEndpoints {
	if c.PairEndpoints == nil {
		return nil
	}
	return c.PairEndpoints.Discover
}

func (c *testCLI) dialVsock() app.DialVsock {
	if c.Dialer == nil {
		return nil
	}
	return c.Dialer.DialContext
}

func saveTestObservation(ctx context.Context, store *state.Store, target string, observation domain.ProbeObservation) error {
	_, err := store.Update(ctx, target, func(machine *domain.Machine) error {
		if machine.Runtime == nil || observation.BootID != machine.Runtime.BootID {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "probe result is stale", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "probe", Value: observation.Kind}, {Label: "reason", Value: "machine runtime changed during the probe"}}, Hint: "run the probe again"}
		}
		copy := observation
		copy.Detail = vmprobe.BoundDetail(copy.Detail)
		if observation.Kind == "health" {
			machine.HealthObservation = &copy
		} else {
			machine.ReadinessObservation = &copy
		}
		return nil
	})
	return err
}

// The default fixture uses real, exact recovery. Tests with synthetic process
// state explicitly set Reconciler to nil; callbacks remain available to test
// command validation before recovery.
type cliRuntimeRecovery struct{ cli *testCLI }

func (r cliRuntimeRecovery) Reconcile(ctx context.Context) error {
	c := r.cli
	return lifecycle.NewMachineService(c.Store, c.Disk, c.Backend, c.Network).RecoverAll(ctx)
}
func (r cliRuntimeRecovery) ReconcileMachine(ctx context.Context, id string) error {
	c := r.cli
	return lifecycle.NewMachineService(c.Store, c.Disk, c.Backend, c.Network).Recover(ctx, id)
}
