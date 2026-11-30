// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/identity"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/probe"
	"github.com/NVIDIA/vmctl/internal/readiness"
	"github.com/NVIDIA/vmctl/internal/state"
)

func newProbeReadinessFactory(dialer readiness.Dialer) ReadinessFactory {
	return func(store *state.Store, emit EmitEvent) WaitMachineReady {
		return func(waitCtx, saveCtx context.Context, machine domain.Machine) error {
			runner := newProbeRunner(dialer, store.Dir(), store.StrictHostKeyChecking(), emit, waitCtx, store.GuestSSHIdentity)
			observation, waitErr := runner.Wait(waitCtx, machine, "readiness")
			if saveErr := saveProbeObservation(saveCtx, store, machine.ID, observation); saveErr != nil {
				return saveErr
			}
			return waitErr
		}
	}
}

func newProbeHealthFactory(dialer readiness.Dialer) HealthFactory {
	return func(store *state.Store, emit EmitEvent) ObserveMachineHealth {
		return func(probeCtx, saveCtx context.Context, machine domain.Machine, wait bool) (domain.ProbeObservation, error) {
			runner := newProbeRunner(dialer, store.Dir(), store.StrictHostKeyChecking(), emit, probeCtx, store.GuestSSHIdentity)
			var observation domain.ProbeObservation
			var probeErr error
			if wait {
				observation, probeErr = runner.Wait(probeCtx, machine, "health")
			} else {
				observation, probeErr = runner.Check(probeCtx, machine, "health")
			}
			if saveErr := saveProbeObservation(saveCtx, store, machine.ID, observation); saveErr != nil {
				if probeErr != nil {
					return observation, diagnostic.WithRelated(probeErr, saveErr)
				}
				return observation, saveErr
			}
			return observation, probeErr
		}
	}
}

func newProbeRunner(dialer readiness.Dialer, stateDir string, strictHostKeys bool, emit EmitEvent, eventCtx context.Context, identities ...func(context.Context, domain.Machine) (identity.Identity, error)) probe.Runner {
	var resolve func(context.Context, domain.Machine) (identity.Identity, error)
	if len(identities) > 0 {
		resolve = identities[0]
	}
	runner := probe.Runner{Providers: map[string]probe.Provider{
		"ssh":         probe.SSHProvider{Identity: resolve, Dialer: dialer, StateDir: stateDir, StrictHostKeyChecking: strictHostKeys, SSH: toolssh.NewLive(nil, nil, nil)},
		"guest-agent": probe.GuestAgentProvider{},
		"http":        probe.HTTPProvider{Dialer: dialer},
		"cloud-init":  probe.CloudInitProvider{},
	}}
	if emit != nil {
		runner.Warn = func(err error) error {
			return emit(eventCtx, Event{Kind: EventWarning, Err: err})
		}
	}
	return runner
}

func saveProbeObservation(ctx context.Context, store *state.Store, target string, observation domain.ProbeObservation) error {
	_, err := store.Update(ctx, target, func(machine *domain.Machine) error {
		if machine.Runtime == nil || observation.BootID != machine.Runtime.BootID {
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "probe result is stale",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "probe", Value: observation.Kind}, {Label: "reason", Value: "machine runtime changed during the probe"}},
				Hint:   "run the probe again",
			}
		}
		copy := observation
		copy.Detail = probe.BoundDetail(copy.Detail)
		if observation.Kind == "health" {
			machine.HealthObservation = &copy
		} else {
			machine.ReadinessObservation = &copy
		}
		return nil
	})
	return err
}
