// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type gatedMediaBackend struct {
	fakeBackend
	store               *state.Store
	beforeErr, afterErr error
	starts, kills       int
	alive               bool
	beforeCommit        func(context.Context) error
}

func (b *gatedMediaBackend) PrepareStart(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	return &domain.Runtime{Generation: fmt.Sprintf("generation-%d", b.starts+1), Phase: domain.RuntimePrepared,
		PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock", Accelerator: options.Accelerator}, nil
}
func (b *gatedMediaBackend) StartWithBootGate(ctx context.Context, machine domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions, commit func(context.Context) error) (*domain.Runtime, error) {
	b.starts++
	b.startMachines = append(b.startMachines, machine)
	if b.beforeErr != nil {
		return nil, b.beforeErr
	}
	if b.beforeCommit != nil {
		if err := b.beforeCommit(ctx); err != nil {
			return nil, err
		}
	}
	if err := commit(ctx); err != nil {
		return nil, err
	}
	saved, err := b.store.Resolve(ctx, machine.ID)
	if err != nil {
		return nil, err
	}
	if saved.BootIntent == nil || saved.BootIntent.ID != machine.BootIntent.ID || saved.Runtime.Generation != machine.Runtime.Generation {
		return nil, errors.New("execution granted without accepted intent")
	}
	b.alive = true
	if b.afterErr != nil {
		return nil, b.afterErr
	}
	runtime := *machine.Runtime
	runtime.Phase = domain.RuntimeRunning
	return &runtime, nil
}
func (b *gatedMediaBackend) Alive(context.Context, domain.Machine) (bool, error) { return b.alive, nil }
func (b *gatedMediaBackend) RuntimeLaunchPresent(context.Context, domain.Machine) (bool, error) {
	return false, nil
}
func (b *gatedMediaBackend) RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error) {
	return domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "host"}, b.alive, nil
}
func (b *gatedMediaBackend) Kill(context.Context, domain.Machine) error {
	b.kills++
	b.alive = false
	return nil
}

func newMediaLifecycle(t *testing.T) (*state.Store, *gatedMediaBackend, MachineService) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, machine := range []domain.Machine{
		{ID: "bmc", Name: "bmc", State: domain.MachineStopped},
		{ID: "target", Name: "node", State: domain.MachineStopped},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), "bmc", "target", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4096)
	digest := sha256.Sum256(data)
	volume := domain.Volume{ID: "installer", Name: "installer", Type: domain.VolumeTypeMedia,
		Path: filepath.Join(store.Dir(), "volumes", "installer", "disk.raw"), SizeBytes: 4096,
		Phase: domain.VolumeReady, ContentSHA256: hex.EncodeToString(digest[:]), OwnerBMCMachineID: "bmc", OwnerTargetID: "target", CreatedAt: time.Unix(1, 0)}
	if err := os.MkdirAll(filepath.Dir(volume.Path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(volume.Path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertMediaVolume(t.Context(), "bmc", "target", volume.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
		m.BootSetting = &domain.BootSetting{ID: "media-selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: &domain.MediaBootSelection{MediaID: volume.ID, SHA256: volume.ContentSHA256, BMCID: "bmc"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runtime := &gatedMediaBackend{store: store}
	service := NewMachineService(store, nil, runtime, nil)
	return store, runtime, service
}

func (b *gatedMediaBackend) ObserveBoot(context.Context, domain.Machine) (backend.BootObservation, error) {
	state := backend.BootAbsent
	if b.alive {
		state = backend.BootExecuting
	}
	return backend.BootObservation{State: state, Identity: domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "host"}}, nil
}
func (b *gatedMediaBackend) ResumeBoot(ctx context.Context, m domain.Machine, options backend.StartOptions, gate func(context.Context) error) error {
	if err := gate(ctx); err != nil {
		return err
	}
	b.alive = true
	return nil
}

func TestMediaBootConsumptionAndPreExecutionFailure(t *testing.T) {
	failure := errors.New("injected start failure")
	for _, stage := range []string{"success", "before execution", "uncertain resume"} {
		t.Run(stage, func(t *testing.T) {
			store, runtime, service := newMediaLifecycle(t)
			if stage == "before execution" {
				runtime.beforeErr = failure
			}
			if stage == "uncertain resume" {
				runtime.afterErr = failure
			}
			_, err := service.Start(t.Context(), "target")
			if stage == "success" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatalf("lost failure: %v", err)
			}
			saved, err := store.Resolve(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			if len(saved.Volumes) != 1 || !saved.Volumes[0].ReadOnly {
				t.Fatal("boot changed media attachment")
			}
			if stage != "success" {
				if saved.BootSetting == nil || saved.BootIntent == nil || saved.Runtime == nil {
					t.Fatalf("accepted intent lost: %#v", saved)
				}
				generation := saved.Runtime.Generation
				runtime.beforeErr = nil
				runtime.afterErr = nil
				if err := service.Recover(t.Context(), "target"); err != nil {
					t.Fatal(err)
				}
				saved, err = store.Resolve(t.Context(), "target")
				if err != nil {
					t.Fatal(err)
				}
				if stage == "uncertain resume" && (runtime.starts != 1 || saved.Runtime.Generation != generation) {
					t.Fatal("lost acknowledgement caused a second boot")
				}
				if stage == "before execution" && runtime.starts != 2 {
					t.Fatal("absent attempt was not retried")
				}
			}
			if saved.BootIntent != nil || saved.BootSetting != nil || saved.State != domain.MachineRunning {
				t.Fatalf("boot not completed: %#v", saved)
			}
		})
	}
}

func TestMediaRestartKeepsLaterSelectionAndCanRearmSameContent(t *testing.T) {
	store, runtime, service := newMediaLifecycle(t)
	if _, err := service.RequestStart(t.Context(), "target", ""); err != nil {
		t.Fatal(err)
	}
	original, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	media := original.BootIntent.Option
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error { m.BootSetting = testNetworkSetting(true); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if !testPendingNetwork(saved) || saved.BootIntent != nil || runtime.startMachines[0].BootIntent.Option.Source != domain.BootMedia {
		t.Fatal("reservation or later selection changed")
	}
	if _, err := service.Kill(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
		m.BootSetting = &domain.BootSetting{ID: "rearmed", Lifetime: domain.BootOnce, Option: media}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if runtime.starts != 2 {
		t.Fatal("explicitly rearmed content did not boot")
	}
}

func TestMediaBootExplicitStopCancelsAcceptedIntent(t *testing.T) {
	store, runtime, service := newMediaLifecycle(t)
	if _, err := service.RequestStart(t.Context(), "target", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Stop(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent != nil || saved.BootSetting == nil || runtime.starts != 0 {
		t.Fatal("stop failed to cancel accepted boot")
	}
}

func TestMediaBootLaunchRevalidatesEjectedIdentity(t *testing.T) {
	store, runtime, service := newMediaLifecycle(t)
	if _, err := store.EjectMediaVolume(t.Context(), "bmc", "target", "installer"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(t.Context(), "target"); err == nil || !strings.Contains(err.Error(), "selected boot media is no longer inserted") {
		t.Fatalf("start error = %v", err)
	}
	if runtime.starts != 0 {
		t.Fatal("launched without selected media")
	}
}
