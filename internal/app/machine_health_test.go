// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestMachineHealthReturnsOrderedTypedResults(t *testing.T) {
	lookupErr := errors.New("simulated missing machine")
	healthProbe := &domain.ProbeSpec{Provider: "http"}
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			actions = append(actions, "resolve "+target)
			switch target {
			case "stopped":
				return domain.Machine{Name: target, State: domain.MachineStopped}, nil
			case "missing":
				return domain.Machine{}, lookupErr
			default:
				return domain.Machine{ID: "healthy-id", Name: target, State: domain.MachineRunning, Probes: &domain.ProbeRegistration{Health: healthProbe}}, nil
			}
		},
		ObserveHealth: func(probeCtx, saveCtx context.Context, machine domain.Machine, wait bool) (domain.ProbeObservation, error) {
			actions = append(actions, "observe "+machine.Name)
			if !wait {
				t.Fatal("health operation did not request wait")
			}
			if _, ok := probeCtx.Deadline(); !ok {
				t.Fatal("probe context has no deadline")
			}
			if saveCtx != t.Context() {
				t.Fatal("save context is not the invocation context")
			}
			return domain.ProbeObservation{Status: domain.ProbeHealthy, Detail: "HTTP 200"}, nil
		},
		Emit: func(_ context.Context, event Event) error {
			actions = append(actions, "emit "+string(event.Kind)+" "+event.Machine)
			return nil
		},
	})

	response, err := service.Health(t.Context(), HealthMachinesRequest{
		Targets: []string{"stopped", "missing", "healthy"}, Wait: true, Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !response.Failed || len(response.Results) != 3 {
		t.Fatalf("response = %#v", response)
	}
	if response.Results[0].Status != string(domain.MachineStopped) || response.Results[0].Detail != "QEMU is not running" {
		t.Fatalf("stopped result = %#v", response.Results[0])
	}
	if !errors.Is(response.Results[1].Err, lookupErr) {
		t.Fatalf("lookup result = %#v", response.Results[1])
	}
	if response.Results[2].Status != string(domain.ProbeHealthy) || response.Results[2].Detail != "HTTP 200" {
		t.Fatalf("healthy result = %#v", response.Results[2])
	}
	wantActions := []string{
		"resolve stopped", "resolve missing", "resolve healthy",
		"emit machine-health-waiting healthy", "observe healthy",
	}
	if !reflect.DeepEqual(actions, wantActions) {
		t.Fatalf("actions = %#v, want %#v", actions, wantActions)
	}
}

func TestMachineHealthReturnsProbeFailureAfterCompletedPrefix(t *testing.T) {
	probeErr := errors.New("simulated probe failure")
	healthProbe := &domain.ProbeSpec{Provider: "http"}
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			if target == "stopped" {
				return domain.Machine{Name: target, State: domain.MachineStopped}, nil
			}
			return domain.Machine{Name: target, State: domain.MachineRunning, Probes: &domain.ProbeRegistration{Health: healthProbe}}, nil
		},
		ObserveHealth: func(context.Context, context.Context, domain.Machine, bool) (domain.ProbeObservation, error) {
			return domain.ProbeObservation{}, probeErr
		},
	})
	response, err := service.Health(t.Context(), HealthMachinesRequest{Targets: []string{"stopped", "running"}, Timeout: time.Second})
	if !errors.Is(err, probeErr) {
		t.Fatalf("Health() error = %v, want %v", err, probeErr)
	}
	if len(response.Results) != 1 || response.Results[0].Machine.Name != "stopped" {
		t.Fatalf("completed prefix = %#v", response.Results)
	}
}
