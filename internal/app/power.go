// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// powerExecutor adapts authenticated BMC requests to the same application
// operations used by the CLI, preserving typed snapshots and error causes.
type powerExecutor struct {
	factory        RuntimeFactory
	stderr         io.Writer
	requestMonitor func(string, vmdconfig.VMDConfig)
}

var _ vmd.PowerExecutor = powerExecutor{}

func (e powerExecutor) Inspect(ctx context.Context, directory, target string, config vmdconfig.VMDConfig) (domain.Machine, error) {
	return e.withRuntime(ctx, directory, config, func(ctx context.Context, machines MachineService) (MachineResponse, error) {
		inspect := machines.InspectExact
		if inspect == nil {
			inspect = machines.Inspect
		}
		if inspect == nil {
			return MachineResponse{}, unavailableMachineOperation("inspect")
		}
		return inspect(ctx, MachineTargetRequest{Target: target})
	})
}

func (e powerExecutor) Apply(ctx context.Context, directory, target, action string, config vmdconfig.VMDConfig) error {
	var change func(context.Context, MachineService) (MachineResponse, error)
	switch action {
	case "On", "ForceOn":
		change = func(ctx context.Context, machines MachineService) (MachineResponse, error) {
			if machines.Start == nil {
				return MachineResponse{}, unavailableMachineOperation("start")
			}
			return machines.Start(ctx, StartMachineRequest{Target: target})
		}
	case "GracefulShutdown":
		change = func(ctx context.Context, machines MachineService) (MachineResponse, error) {
			if machines.Stop == nil {
				return MachineResponse{}, unavailableMachineOperation("stop")
			}
			return machines.Stop(ctx, MachineTargetRequest{Target: target})
		}
	case "ForceOff":
		change = func(ctx context.Context, machines MachineService) (MachineResponse, error) {
			if machines.Kill == nil {
				return MachineResponse{}, unavailableMachineOperation("kill")
			}
			return machines.Kill(ctx, MachineTargetRequest{Target: target})
		}
	case "GracefulRestart", "ForceRestart", "PowerCycle", "ACPowerCycle":
		change = func(ctx context.Context, machines MachineService) (MachineResponse, error) {
			if machines.Restart == nil {
				return MachineResponse{}, unavailableMachineOperation("restart")
			}
			return machines.Restart(ctx, RestartMachineRequest{
				Target: target, Force: action != "GracefulRestart",
			})
		}
	default:
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power action is not supported"}
	}
	_, err := e.withRuntime(ctx, directory, config, change)
	return err
}

func (e powerExecutor) EnsureDeviceOn(ctx context.Context, directory, target string, authorize func(context.Context) error, config vmdconfig.VMDConfig) error {
	_, err := e.withApplication(ctx, directory, config, "device power", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		if runtime.ensureDeviceOn == nil {
			return domain.Machine{}, unavailableMachineOperation("ensure chip power")
		}
		return runtime.ensureDeviceOn(ctx, target, authorize)
	})
	return err
}

func (e powerExecutor) withRuntime(ctx context.Context, directory string, config vmdconfig.VMDConfig, operation func(context.Context, MachineService) (MachineResponse, error)) (domain.Machine, error) {
	return e.withApplication(ctx, directory, config, "BMC power", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		response, err := operation(ctx, runtime.Machines)
		return response.Machine, err
	})
}

func (e powerExecutor) withApplication(ctx context.Context, directory string, config vmdconfig.VMDConfig, purpose string, operation func(context.Context, Runtime) (domain.Machine, error)) (_ domain.Machine, returnErr error) {
	if e.factory == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: purpose + " application runtime is unavailable"}
	}
	defer func() {
		if returnErr != nil {
			code := diagnostic.CodeUnavailable
			sensitive := purpose == "BMC power"
			if d := diagnostic.Primary(returnErr); d != nil && !sensitive {
				code = d.Code
			}
			returnErr = &diagnostic.Error{Code: code, Summary: purpose + " operation could not be completed", Cause: returnErr, CauseSensitive: sensitive}
		}
	}()
	return e.withScopedApplication(ctx, directory, config, purpose, operation)
}

// withScopedApplication shares lifecycle construction and closure while leaving
// existing durable-intent diagnostics intact for the broker's wire renderer.
func (e powerExecutor) withScopedApplication(ctx context.Context, directory string, config vmdconfig.VMDConfig, purpose string, operation func(context.Context, Runtime) (domain.Machine, error)) (_ domain.Machine, returnErr error) {
	if e.factory == nil {
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: purpose + " application runtime is unavailable"}
	}
	config = normalizedVMDConfig(config)
	if err := config.Validate(); err != nil {
		return domain.Machine{}, err
	}
	defer func() {
		if e.requestMonitor != nil {
			e.requestMonitor(directory, config)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, config.ActionTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return domain.Machine{}, err
	}
	stderr := e.stderr
	if stderr == nil {
		stderr = io.Discard
	}
	logger, err := logging.New(stderr, config.LogLevel)
	if err != nil {
		return domain.Machine{}, err
	}
	environment := os.Environ()
	ctx = invocation.WithProcessState(logging.WithLogger(ctx, logger), directory, environment)
	runtime, err := e.factory(ctx, Scope{
		StateDir: directory, WorkingDir: directory, Environment: environment,
		DaemonRequest: true, VMDConfig: config,
		Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: stderr,
	})
	if err != nil {
		return domain.Machine{}, err
	}
	defer func() {
		if runtime.Close != nil {
			if closeErr := runtime.Close(); closeErr != nil {
				cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: purpose + " application runtime could not be closed", Cause: closeErr}
				returnErr = errors.Join(returnErr, cleanup)
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return domain.Machine{}, err
	}
	return operation(ctx, runtime)
}

func (e powerExecutor) ApplyShutdownOperation(ctx context.Context, directory string, op domain.PowerOperation, config vmdconfig.VMDConfig) error {
	_, err := e.withScopedApplication(ctx, directory, config, "BMC power", func(ctx context.Context, r Runtime) (domain.Machine, error) {
		if r.machinePower == nil {
			return domain.Machine{}, unavailableMachineOperation("apply BMC shutdown")
		}
		return r.machinePower.ApplyShutdownOperation(ctx, op)
	})
	return err
}

func (e powerExecutor) RequestRestart(ctx context.Context, directory, target string, force bool, generation, operationID string, config vmdconfig.VMDConfig) (domain.Machine, error) {
	return e.withScopedApplication(ctx, directory, config, "BMC power", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		if runtime.machinePower == nil {
			return domain.Machine{}, unavailableMachineOperation("request restart")
		}
		return runtime.machinePower.RequestPowerRestart(ctx, target, force, generation, operationID)
	})
}

func (e powerExecutor) RecoverRestart(ctx context.Context, directory string, operation domain.PowerOperation, config vmdconfig.VMDConfig) error {
	_, err := e.withScopedApplication(ctx, directory, config, "BMC power", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		if runtime.machinePower == nil {
			return domain.Machine{}, unavailableMachineOperation("recover restart")
		}
		return domain.Machine{}, runtime.machinePower.RecoverPowerRestart(ctx, operation)
	})
	return err
}

func (e powerExecutor) FailOperation(ctx context.Context, directory string, failure lifecycle.PowerFailure, config vmdconfig.VMDConfig) error {
	_, err := e.withScopedApplication(ctx, directory, config, "BMC power", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		if runtime.machinePower == nil {
			return domain.Machine{}, unavailableMachineOperation("finalize power operation")
		}
		return domain.Machine{}, runtime.machinePower.FailPowerOperation(ctx, failure)
	})
	return err
}

func (e powerExecutor) RequestStart(ctx context.Context, directory, target, operationID string, config vmdconfig.VMDConfig) (domain.Machine, error) {
	return e.withScopedApplication(ctx, directory, config, "BMC power", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		starter, ok := runtime.machinePower.(interface {
			RequestStart(context.Context, string, string, ...backend.StartOptions) (domain.Machine, error)
		})
		if !ok {
			return domain.Machine{}, unavailableMachineOperation("accept boot")
		}
		return starter.RequestStart(ctx, target, operationID)
	})
}
