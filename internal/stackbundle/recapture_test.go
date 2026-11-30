// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type topOnlyRuntime struct {
	*testRuntime
	calls atomic.Int32
}

func (r *topOnlyRuntime) CaptureDisk(ctx context.Context, m domain.Machine, parent, path string) error {
	if parent == "" {
		return errors.New("unexpected full-disk capture")
	}
	info, err := (overlayDisks{}).Inspect(ctx, m.DiskPath)
	if err != nil {
		return err
	}
	if info.FullBackingFilename != parent {
		return errors.New("restored live disk is not an overlay on its original base")
	}
	r.calls.Add(1)
	return r.testRuntime.CaptureDisk(ctx, m, parent, path)
}

func TestLegacySnapshotRestoreRecapturesOnlyTopLayers(t *testing.T) {
	s, checkpoint, runtime := fixture(t)
	s.Runtime = &standaloneCapture{testRuntime: runtime}
	if err := s.Freeze(t.Context(), "cluster", checkpoint); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	s.RestoreMachine = func(ctx context.Context, id, _, _ string) error {
		_, err := s.Store.Update(ctx, id, func(m *domain.Machine) error {
			m.Runtime = &domain.Runtime{}
			m.State = domain.MachineFrozen
			return nil
		})
		return err
	}
	s.UnfreezeMachine = func(ctx context.Context, id string) (domain.Machine, error) {
		return s.Store.Update(ctx, id, func(m *domain.Machine) error { m.State = domain.MachineRunning; return nil })
	}
	if err := s.Restore(t.Context(), checkpoint); err != nil {
		t.Fatal(err)
	}
	s.WithFrozen = func(ctx context.Context, ids []string, capture func([]domain.Machine) error) error {
		var machines []domain.Machine
		for _, id := range ids {
			m, err := s.Store.Update(ctx, id, func(m *domain.Machine) error { m.State = domain.MachineFrozen; return nil })
			if err != nil {
				return err
			}
			machines = append(machines, m)
		}
		return capture(machines)
	}
	top := &topOnlyRuntime{testRuntime: runtime}
	s.Runtime = top
	s.CaptureWorkers = 2
	if err := s.Freeze(t.Context(), "cluster", filepath.Join(t.TempDir(), "recapture")); err != nil {
		t.Fatal(err)
	}
	if top.calls.Load() != 3 {
		t.Fatalf("top layer captures = %d", top.calls.Load())
	}
}
