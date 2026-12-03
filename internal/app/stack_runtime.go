// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/network"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type ConfigureStackPowerBinding func(context.Context, string, string, time.Time) error
type AttachStackMachineNetwork func(context.Context, string, string, domain.MachineNIC) (domain.Machine, error)
type UpdateStackMachineBootOrder func(context.Context, string, string, []string, []string) (domain.Machine, error)
type UpdateStackMachineResources func(context.Context, string, string, lifecycle.StackMachineResources, lifecycle.StackMachineResources) (domain.Machine, error)
type UpdateStackMachineHardware func(context.Context, string, string, lifecycle.StackMachineHardware, lifecycle.StackMachineHardware) (domain.Machine, error)
type UpdateStackMachineNetworks func(context.Context, string, string, []domain.MachineNIC, []domain.MachineNIC) (domain.Machine, error)
type PreflightStackNetworkLink func(context.Context, domain.Network, string, string) error
type CreateStackNetworkLink func(context.Context, domain.Network, string, string) (network.LinkResult, error)
type RemoveStackNetworkLink func(context.Context, string, string) (network.LinkResult, error)
type EnsureStackVolume func(context.Context, domain.Volume) (domain.Volume, error)
type DestroyStackVolume func(context.Context, string) (domain.Volume, error)

type StackRuntimeConfig struct {
	VMDConfig              vmdconfig.VMDConfig
	Store                  *state.Store
	CreateNetwork          CreateResolvedNetwork
	DestroyNetwork         DestroyResolvedNetwork
	EnsureVolume           EnsureStackVolume
	DestroyVolume          DestroyStackVolume
	PreflightNetworkLink   PreflightStackNetworkLink
	CreateNetworkLink      CreateStackNetworkLink
	RemoveNetworkLink      RemoveStackNetworkLink
	CreateMachine          CreateResolvedMachine
	ConfigurePowerBinding  ConfigureStackPowerBinding
	AttachMachineNetwork   AttachStackMachineNetwork
	UpdateMachineBootOrder UpdateStackMachineBootOrder
	UpdateMachineResources UpdateStackMachineResources
	UpdateMachineNetworks  UpdateStackMachineNetworks
	UpdateMachineHardware  UpdateStackMachineHardware
	StartMachine           StartResolvedMachine
	StopMachine            ChangeResolvedMachineState
	KillMachine            ChangeResolvedMachineState
	DestroyMachine         DestroyResolvedMachine
	WaitReady              WaitMachineReady
	ExportObserver         network.ExportObserver
	Emit                   EmitEvent
	Now                    func() time.Time
}

type stackRuntime struct {
	config        StackRuntimeConfig
	pendingStarts map[string]context.CancelFunc
}

func NewStackRuntime(config StackRuntimeConfig) vmstack.Runtime {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	return &stackRuntime{config: config, pendingStarts: make(map[string]context.CancelFunc)}
}

func (r *stackRuntime) CreateNetwork(ctx context.Context, value domain.Network) error {
	if r.config.CreateNetwork == nil {
		return unavailableNetworkOperation("create stack network")
	}
	_, err := r.config.CreateNetwork(ctx, network.CreationRequest{
		ID: value.ID, Name: value.Name, Bridge: value.Bridge, MTU: value.MTU,
		Options: value.Options,
		Stack:   value.Stack, CreatedAt: value.CreatedAt,
	})
	return err
}

func (r *stackRuntime) EnsureVolume(ctx context.Context, value domain.Volume) (domain.Volume, error) {
	if r.config.EnsureVolume == nil {
		return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack volume creation is unavailable"}
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.ActionTimeout)
	defer cancel()
	return r.config.EnsureVolume(opCtx, value)
}

func (r *stackRuntime) DestroyVolume(ctx context.Context, target string) (domain.Volume, error) {
	if r.config.DestroyVolume == nil {
		return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack volume deletion is unavailable"}
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.ActionTimeout)
	defer cancel()
	return r.config.DestroyVolume(opCtx, target)
}

func (r *stackRuntime) PreflightNetworkLink(ctx context.Context, value domain.Network, externalInterface, ownerStack, source string) error {
	if r.config.PreflightNetworkLink == nil {
		return unavailableNetworkOperation("preflight stack network link")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	err := r.config.PreflightNetworkLink(opCtx, value, externalInterface, ownerStack)
	return r.stackNetworkLinkError(err, value, externalInterface, "up", vmstack.DownOptions{Source: source})
}

func (r *stackRuntime) EnsureNetworkLink(ctx context.Context, value domain.Network, externalInterface, ownerStack, source string) (domain.NetworkLink, error) {
	if r.config.CreateNetworkLink == nil {
		return domain.NetworkLink{}, unavailableNetworkOperation("create stack network link")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	result, err := r.config.CreateNetworkLink(opCtx, value, externalInterface, ownerStack)
	return result.Link, r.stackNetworkLinkError(err, value, externalInterface, "up", vmstack.DownOptions{Source: source})
}

func (r *stackRuntime) RemoveNetworkLink(ctx context.Context, value domain.Network, ownerStack string, options vmstack.DownOptions) error {
	if r.config.RemoveNetworkLink == nil {
		return unavailableNetworkOperation("remove stack network link")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	_, err := r.config.RemoveNetworkLink(opCtx, value.ID, ownerStack)
	return r.stackNetworkLinkError(err, value, "", "down", options)
}

func (r *stackRuntime) stackNetworkLinkError(err error, value domain.Network, externalInterface, command string, options vmstack.DownOptions) error {
	if err == nil {
		return nil
	}
	var privilege *network.HostPrivilegeError
	if !errors.As(err, &privilege) {
		return err
	}
	arguments := []string{"stack", command}
	if command == "down" {
		if options.Force {
			arguments = append(arguments, "--force")
		}
		if options.RemoveOrphans && options.RegisteredStack == "" {
			arguments = append(arguments, "--remove-orphans")
		}
	}
	if options.RegisteredStack != "" {
		arguments = append(arguments, options.RegisteredStack)
	} else if options.Source != "" {
		arguments = append(arguments, "-f", options.Source)
	}
	retry, executableErr := privilegedStackCommand(r.config.Store.Dir(), arguments...)
	fields := []diagnostic.Field{{Label: "network", Value: value.Name}}
	if externalInterface != "" {
		fields = append(fields, diagnostic.Field{Label: "external interface", Value: externalInterface})
	}
	fields = append(fields, diagnostic.Field{Label: "required capability", Value: privilege.RequiredCapability()})
	return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "host privileges are required to manage the stack network link", Fields: fields, Hint: fmt.Sprintf("retry stack %s with '%s'", command, retry), Cause: err, Related: []error{executableErr}}
}

func (r *stackRuntime) CreateMachine(ctx context.Context, resolved vmstack.ResolvedMachine) (domain.Machine, error) {
	if r.config.CreateMachine == nil {
		return domain.Machine{}, unavailableMachineOperation("create stack machine")
	}
	now := r.config.Now
	if now == nil {
		now = time.Now
	}
	machine := machineFromResolvedSpec(resolved.Spec, now().UTC())
	machine.Devices = append([]domain.DeviceAttachment(nil), resolved.Devices...)
	machine.Volumes = append([]domain.VolumeAttachment(nil), resolved.Volumes...)
	image := resolved.Image
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.ActionTimeout)
	defer cancel()
	return r.config.CreateMachine(opCtx, lifecycle.CreationRequest{
		Machine: machine, Image: &image, Start: false,
		StartOptions: backend.StartOptions{WaitForCloudInit: resolved.WaitReady, Accelerator: resolved.Accelerator},
	})
}

func (r *stackRuntime) ConfigurePowerBinding(ctx context.Context, bmcMachineID, targetMachineID string) error {
	if r.config.ConfigurePowerBinding == nil {
		return unavailableMachineOperation("configure stack power binding")
	}
	now := r.config.Now
	if now == nil {
		now = time.Now
	}
	return r.config.ConfigurePowerBinding(ctx, bmcMachineID, targetMachineID, now().UTC())
}

func (r *stackRuntime) AttachMachineNetwork(ctx context.Context, target, stack string, nic domain.MachineNIC) (domain.Machine, error) {
	if r.config.AttachMachineNetwork == nil {
		return domain.Machine{}, unavailableMachineOperation("attach stack network")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	return r.config.AttachMachineNetwork(opCtx, target, stack, nic)
}

func (r *stackRuntime) UpdateMachineBootOrder(ctx context.Context, target, stack string, expected, desired []string) (domain.Machine, error) {
	if r.config.UpdateMachineBootOrder == nil {
		return domain.Machine{}, unavailableMachineOperation("update stack machine boot order")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.ActionTimeout)
	defer cancel()
	return r.config.UpdateMachineBootOrder(opCtx, target, stack, expected, desired)
}

func (r *stackRuntime) UpdateMachineResources(ctx context.Context, target, stack string, expected, desired vmstack.MachineResources) (domain.Machine, error) {
	if r.config.UpdateMachineResources == nil {
		return domain.Machine{}, unavailableMachineOperation("update stack machine resources")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.ActionTimeout)
	defer cancel()
	return r.config.UpdateMachineResources(opCtx, target, stack,
		lifecycle.StackMachineResources{QEMU: expected.QEMU, MachineType: expected.MachineType, CPUs: expected.CPUs, MemoryMiB: expected.MemoryMiB, HugetlbBacked: expected.HugetlbBacked, MemoryMergeDisabled: expected.MemoryMergeDisabled, TPM: expected.TPM},
		lifecycle.StackMachineResources{QEMU: desired.QEMU, MachineType: desired.MachineType, CPUs: desired.CPUs, MemoryMiB: desired.MemoryMiB, HugetlbBacked: desired.HugetlbBacked, MemoryMergeDisabled: desired.MemoryMergeDisabled, TPM: desired.TPM},
	)
}

func (r *stackRuntime) UpdateMachineNetworks(ctx context.Context, target, stack string, expected, desired []domain.MachineNIC) (domain.Machine, error) {
	if r.config.UpdateMachineNetworks == nil {
		return domain.Machine{}, unavailableMachineOperation("update stack networks")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	return r.config.UpdateMachineNetworks(opCtx, target, stack, expected, desired)
}

func (r *stackRuntime) StartMachine(ctx context.Context, target string, waitForCloudInit bool, accelerator acceleration.Policy) (domain.Machine, error) {
	if r.config.StartMachine == nil {
		return domain.Machine{}, unavailableMachineOperation("start stack machine")
	}
	opCtx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(r.config.VMDConfig.RuntimeLaunchTimeout, cancel)
	running, err := r.config.StartMachine(opCtx, target, backend.StartOptions{WaitForCloudInit: waitForCloudInit, Accelerator: accelerator})
	timer.Stop()
	if err != nil {
		cancel()
		return domain.Machine{}, err
	}
	r.retainStartContext(running.ID, waitForCloudInit, cancel)
	return running, nil
}

func (r *stackRuntime) retainStartContext(target string, waitReady bool, cancel context.CancelFunc) {
	if !waitReady {
		cancel()
		return
	}
	if previous := r.pendingStarts[target]; previous != nil {
		previous()
	}
	r.pendingStarts[target] = cancel
}

func (r *stackRuntime) releaseStartContext(target string) {
	if cancel := r.pendingStarts[target]; cancel != nil {
		delete(r.pendingStarts, target)
		cancel()
	}
}

func (r *stackRuntime) WaitMachineReady(ctx context.Context, target, rawTimeout string) error {
	defer r.releaseStartContext(target)
	if r.config.Store == nil || r.config.WaitReady == nil {
		return unavailableMachineOperation("wait for stack machine readiness")
	}
	timeout := 30 * time.Minute
	if rawTimeout != "" {
		parsed, err := time.ParseDuration(rawTimeout)
		if err != nil || parsed <= 0 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "readiness timeout is invalid", Fields: []diagnostic.Field{{Label: "received timeout", Value: rawTimeout}, {Label: "expected", Value: "a duration greater than zero"}}, Cause: err}
		}
		timeout = parsed
	}
	machine, err := r.config.Store.Resolve(ctx, target)
	if err != nil {
		return err
	}
	if r.config.Emit != nil {
		if err := r.config.Emit(ctx, Event{Kind: EventMachineWaiting, Machine: machine.Name}); err != nil {
			return err
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.config.WaitReady(waitCtx, ctx, machine)
}

func (r *stackRuntime) StopMachine(ctx context.Context, target string) (domain.Machine, error) {
	return stackMachineTransitionWithTimeout(ctx, target, "stop stack machine", r.config.StopMachine, r.config.VMDConfig.RuntimeControlTimeout)
}

func (r *stackRuntime) KillMachine(ctx context.Context, target string) (domain.Machine, error) {
	return stackMachineTransitionWithTimeout(ctx, target, "kill stack machine", r.config.KillMachine, r.config.VMDConfig.RuntimeControlTimeout)
}

func stackMachineTransition(ctx context.Context, target, operation string, change ChangeResolvedMachineState) (domain.Machine, error) {
	return stackMachineTransitionWithTimeout(ctx, target, operation, change, vmdconfig.Default().RuntimeControlTimeout)
}

func stackMachineTransitionWithTimeout(ctx context.Context, target, operation string, change ChangeResolvedMachineState, timeout time.Duration) (domain.Machine, error) {
	if change == nil {
		return domain.Machine{}, unavailableMachineOperation(operation)
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	machine, err := change(opCtx, target)
	if err != nil && ctx.Err() == nil && machine.State == domain.MachineStopped && lifecycle.IsAppliedTransitionContextError(err) {
		return machine, nil
	}
	return machine, err
}

func (r *stackRuntime) DestroyMachine(ctx context.Context, target string) (domain.Machine, error) {
	if r.config.DestroyMachine == nil {
		return domain.Machine{}, unavailableMachineOperation("destroy stack machine")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.CleanupTimeout)
	defer cancel()
	return r.config.DestroyMachine(opCtx, lifecycle.DestructionRequest{Target: target, RemovePublications: true, AllowStackManaged: true})
}

func (r *stackRuntime) DestroyNetwork(ctx context.Context, value domain.Network, options vmstack.DownOptions) error {
	if r.config.DestroyNetwork == nil {
		return unavailableNetworkOperation("destroy stack network")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
	_, err := r.config.DestroyNetwork(opCtx, network.DestructionRequest{Target: value.ID, AllowStackManaged: true})
	cancel()
	if err == nil {
		return nil
	}
	var cleanup *network.RuntimeCleanupError
	if !errors.As(err, &cleanup) {
		return err
	}
	var privilege *network.HostPrivilegeError
	if errors.As(err, &privilege) {
		arguments := []string{"stack", "down"}
		if options.Force {
			arguments = append(arguments, "--force")
		}
		if options.RemoveOrphans && options.RegisteredStack == "" {
			arguments = append(arguments, "--remove-orphans")
		}
		if options.RegisteredStack != "" {
			arguments = append(arguments, options.RegisteredStack)
		} else if options.Source != "" {
			arguments = append(arguments, "-f", options.Source)
		}
		retry, executableErr := privilegedStackCommand(r.config.Store.Dir(), arguments...)
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "host privileges are required to delete the stack network", Fields: []diagnostic.Field{{Label: "network", Value: cleanup.Network.Name}, {Label: "required capability", Value: privilege.RequiredCapability()}, {Label: "recovery", Value: "the network record was restored"}}, Hint: fmt.Sprintf("retry stack destruction with '%s'", retry), Cause: err, Related: []error{executableErr}}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network could not be deleted", Fields: []diagnostic.Field{{Label: "network", Value: cleanup.Network.Name}, {Label: "stage", Value: "remove network runtime"}, {Label: "recovery", Value: "the network record was restored"}}, Hint: "inspect the network runtime before retrying", Cause: err}
}

func (r *stackRuntime) InspectNetworkExports(ctx context.Context, config vmstack.Config) error {
	if r.config.Store == nil || r.config.ExportObserver == nil {
		return nil
	}
	networks, err := r.config.Store.ListNetworks(ctx)
	if err != nil {
		return err
	}
	wanted := make(map[string]struct{})
	for localName, networkConfig := range config.Networks {
		wanted[vmstack.NetworkName(localName, networkConfig)] = struct{}{}
	}
	for _, vm := range config.VMs {
		for _, nic := range vm.NICs {
			wanted[vmstack.NICNetworkName(nic.Network, config.Networks)] = struct{}{}
		}
	}
	for _, value := range networks {
		if value.Stack == config.Name {
			wanted[value.Name] = struct{}{}
		}
	}
	exports, err := r.config.Store.ListNetworkExports(ctx)
	if err != nil {
		return err
	}
	exportsByNetwork := make(map[string]domain.NetworkExport, len(exports))
	for _, export := range exports {
		exportsByNetwork[export.NetworkID] = export
	}
	for _, value := range networks {
		if _, used := wanted[value.Name]; !used {
			continue
		}
		export, exists := exportsByNetwork[value.ID]
		if !exists || export.DesiredState != domain.ExportVisible {
			continue
		}
		observeCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.NetworkOperationTimeout)
		observed, observeErr := r.config.ExportObserver.Observe(observeCtx, value, export)
		cancel()
		if observeErr != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network export could not be inspected", Fields: []diagnostic.Field{{Label: "network", Value: value.Name}}, Cause: observeErr}
		}
		if observed == domain.ExportRuntimePresent || observed == domain.ExportRuntimeAttached {
			continue
		}
		if r.config.Emit != nil {
			if err := r.config.Emit(ctx, Event{Kind: EventNetworkExportDrift, Network: value.Name, State: string(observed)}); err != nil {
				return err
			}
		}
	}
	return nil
}

func privilegedStackCommand(stateDir string, arguments ...string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		executable = "vm"
	}
	command := []string{"sudo", shellStackArgument(executable), "--state-dir", shellStackArgument(stateDir)}
	for _, argument := range arguments {
		command = append(command, shellStackArgument(argument))
	}
	return strings.Join(command, " "), err
}

func shellStackArgument(value string) string {
	if value != "" && !strings.ContainsAny(value, " \t\n'\"") {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func (r *stackRuntime) UpdateMachineHardware(ctx context.Context, target, stack string, expected, desired lifecycle.StackMachineHardware) (domain.Machine, error) {
	if r.config.UpdateMachineHardware == nil {
		return domain.Machine{}, unavailableMachineOperation("update stack machine hardware")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.config.VMDConfig.ActionTimeout)
	defer cancel()
	return r.config.UpdateMachineHardware(opCtx, target, stack, expected, desired)
}
