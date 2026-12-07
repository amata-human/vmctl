// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/invocation"
)

func (s transitionService) gracefulShutdown(ctx context.Context, m domain.Machine) error {
	watcher, ok := s.Store.(interface {
		WatchShutdown(context.Context, string) (context.Context, func())
	})
	if !ok {
		return s.Backend.Stop(ctx, m)
	}
	wait, done := watcher.WatchShutdown(ctx, m.ID)
	defer done()
	current, err := s.Store.Resolve(ctx, m.ID)
	if err != nil {
		return err
	}
	forced := func(m domain.Machine) bool { return m.ForceStopID != "" || m.BootIntent != nil && m.BootIntent.Force }
	if !forced(current) {
		err = s.Backend.Stop(invocation.WithShutdownWait(ctx, wait), m)
		if !errors.Is(err, context.Canceled) || ctx.Err() != nil || !errors.Is(context.Cause(wait), invocation.ErrShutdownWaitInterrupted) {
			return err
		}
		current, err = s.Store.Resolve(ctx, m.ID)
		if err != nil {
			return err
		}
		if !forced(current) {
			return invocation.ErrShutdownWaitInterrupted
		}
	}
	if current.Runtime == nil || current.Runtime.Generation != m.Runtime.Generation {
		return nil
	}
	var alive bool
	switch observer := s.Backend.(type) {
	case RuntimeIdentityObserver:
		_, alive, err = observer.RuntimeIdentity(ctx, current)
	case RuntimeObserver:
		alive, err = observer.Alive(ctx, current)
	default:
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime cannot be observed before forced shutdown", Fields: []diagnostic.Field{{Label: "machine", Value: m.ID}}}
	}
	if err != nil {
		return err
	}
	if !alive {
		if cleaner, ok := s.Backend.(interface {
			CleanupExitedRuntime(context.Context, domain.Machine) error
		}); ok {
			return cleaner.CleanupExitedRuntime(ctx, current)
		}
		return nil
	}
	killCtx, cancel := context.WithTimeout(ctx, s.config().ForcedShutdownTimeout)
	defer cancel()
	return s.Backend.Kill(killCtx, current)
}

// KillAndWait commits desired state before waiting for exclusive execution.
func (s MachineService) KillAndWait(ctx context.Context, target string, schedule func(string)) (domain.Machine, error) {
	m, err := s.store.Resolve(ctx, target)
	if err != nil {
		return m, err
	}
	request, err := identifier.NewCompact()
	if err != nil {
		return m, err
	}
	if request, err = s.store.RequestForceStop(ctx, m.ID, request); err != nil {
		return m, err
	}
	if schedule != nil {
		schedule(m.ID)
	}
	return s.ApplyForceStop(ctx, m.ID, request)
}

// ApplyForceStop consumes only the accepted stop while holding the machine claim.
func (s MachineService) ApplyForceStop(ctx context.Context, id, request string) (domain.Machine, error) {
	return withMachineOperationClaim(ctx, s.store, id, func(id string) (domain.Machine, error) {
		m, err := s.store.Resolve(ctx, id)
		if err != nil {
			return m, err
		}
		if m.ForceStopID != request {
			if m.ForceStopID == "" && m.DesiredState == domain.MachineStopped && m.State == domain.MachineStopped && m.Runtime == nil {
				return m, nil
			}
			return m, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "forced stop was superseded", Fields: []diagnostic.Field{{Label: "machine", Value: id}}}
		}
		if m.Runtime == nil {
			if err = s.discoverForCleanup(ctx, id, true); err != nil {
				return m, err
			}
			m, err = s.store.Resolve(ctx, id)
			if err != nil {
				return m, err
			}
		}
		if m.Runtime != nil || m.State != domain.MachineStopped {
			m, err = s.kill(ctx, id)
			if err != nil {
				return m, err
			}
		}
		if err = s.store.FinishForceStop(ctx, id, request); err != nil {
			return m, err
		}
		return s.store.Resolve(ctx, id)
	})
}
