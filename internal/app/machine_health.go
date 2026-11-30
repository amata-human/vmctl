// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type HealthMachines func(context.Context, HealthMachinesRequest) (HealthMachinesResponse, error)

type HealthMachinesRequest struct {
	Targets []string
	Wait    bool
	Timeout time.Duration
}

type MachineHealthResult struct {
	Machine domain.Machine
	Status  string
	Detail  string
	Err     error
}

type HealthMachinesResponse struct {
	Results []MachineHealthResult
	Failed  bool
}

func (s machineApplication) health(ctx context.Context, request HealthMachinesRequest) (HealthMachinesResponse, error) {
	response := HealthMachinesResponse{Results: make([]MachineHealthResult, 0, len(request.Targets))}
	if request.Timeout <= 0 {
		return response, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "health timeout must be positive",
			Fields: []diagnostic.Field{{Label: "received value", Value: request.Timeout.String()}, {Label: "expected", Value: "a duration greater than zero"}},
		}
	}
	if s.config.ResolveMachine == nil {
		return response, unavailableMachineOperation("health")
	}
	for _, target := range request.Targets {
		machine, err := s.config.ResolveMachine(ctx, target)
		if err != nil {
			response.Results = append(response.Results, MachineHealthResult{Err: err})
			response.Failed = true
			continue
		}
		result := MachineHealthResult{Machine: machine}
		switch {
		case machine.State != domain.MachineRunning:
			result.Status, result.Detail = string(machine.State), "QEMU is not running"
			response.Failed = true
		case machine.Probes == nil || machine.Probes.Health == nil:
			result.Status, result.Detail = string(domain.ProbeUnknown), "no health probe registered"
			response.Failed = true
		case s.config.ObserveHealth == nil:
			result.Status, result.Detail = string(domain.ProbeUnavailable), "probe runner is unavailable"
			response.Failed = true
		default:
			if request.Wait && s.config.Emit != nil {
				if err := s.config.Emit(ctx, Event{Kind: EventMachineHealthWaiting, Machine: machine.Name}); err != nil {
					return response, err
				}
			}
			probeCtx, cancel := context.WithTimeout(ctx, request.Timeout)
			observation, err := s.config.ObserveHealth(probeCtx, ctx, machine, request.Wait)
			cancel()
			if err != nil {
				return response, err
			}
			result.Status, result.Detail = string(observation.Status), observation.Detail
			response.Failed = response.Failed || observation.Status != domain.ProbeHealthy
		}
		response.Results = append(response.Results, result)
	}
	return response, nil
}
