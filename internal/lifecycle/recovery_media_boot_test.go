// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/state"
)

type durableBootBackend struct {
	fakeBackend
	execution      string
	observationErr error
	resumeErr      error
	remainPaused   bool
	resumeOptions  backend.StartOptions
	resumes        int
	starts         int
	kills          int
}

func (b *durableBootBackend) ObserveBoot(context.Context, domain.Machine) (backend.BootObservation, error) {
	return backend.BootObservation{State: b.execution, Identity: domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "host"}}, b.observationErr
}
func (b *durableBootBackend) ResumeBoot(ctx context.Context, m domain.Machine, options backend.StartOptions, gate func(context.Context) error) error {
	if err := gate(ctx); err != nil {
		return err
	}
	b.resumeOptions = options
	b.resumes++
	if !b.remainPaused {
		b.execution = backend.BootExecuting
	}
	return b.resumeErr
}
func (b *durableBootBackend) Start(ctx context.Context, m domain.Machine, n domain.NetworkAttachment, o backend.StartOptions) (*domain.Runtime, error) {
	b.starts++
	return b.fakeBackend.Start(ctx, m, n, o)
}
func (b *durableBootBackend) Kill(context.Context, domain.Machine) error {
	b.kills++
	b.execution = backend.BootAbsent
	return nil
}
func (b *durableBootBackend) Alive(context.Context, domain.Machine) (bool, error) {
	return b.execution != backend.BootAbsent, b.observationErr
}
func (b *durableBootBackend) RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error) {
	return domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "host"}, b.execution != backend.BootAbsent, b.observationErr
}

func TestAcceptedBootAdoptsExecutingGenerationForEverySource(t *testing.T) {
	for _, source := range []string{domain.BootDisk, domain.BootNetwork, domain.BootMedia} {
		for _, lifetime := range []string{domain.BootOnce, domain.BootPersistent} {
			t.Run(source+"/"+lifetime, func(t *testing.T) {
				store := state.MustNew(t.TempDir())
				defer func() {
					if err := store.Close(); err != nil {
						t.Error(err)
					}
				}()
				option := domain.BootOption{Source: source}
				if source == domain.BootMedia {
					option.Media = &domain.MediaBootSelection{MediaID: "installer", BMCID: "bmc", SHA256: strings.Repeat("a", 64)}
				}
				machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
					BootSetting: &domain.BootSetting{ID: "selected", Lifetime: lifetime, Option: option},
					BootIntent:  &domain.BootIntent{ID: "accepted", SettingID: "selected", Lifetime: lifetime, Option: option, Accelerator: "auto"},
					Runtime:     &domain.Runtime{Generation: "same-generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
				if err := store.Add(t.Context(), machine); err != nil {
					t.Fatal(err)
				}
				provider := &durableBootBackend{execution: backend.BootExecuting}
				service := NewMachineService(store, nil, provider, nil)
				for range 2 {
					if err := service.Recover(t.Context(), machine.ID); err != nil {
						t.Fatal(err)
					}
				}
				saved, err := store.Resolve(t.Context(), machine.ID)
				if err != nil {
					t.Fatal(err)
				}
				if saved.State != domain.MachineRunning || saved.Runtime.Generation != "same-generation" || saved.BootIntent != nil {
					t.Fatalf("not completed: %#v", saved)
				}
				if (saved.BootSetting == nil) != (lifetime == domain.BootOnce) {
					t.Fatalf("selection lifetime lost: %#v", saved.BootSetting)
				}
				if provider.starts != 0 || provider.resumes != 0 || provider.kills != 0 {
					t.Fatalf("recovery created runtime effects: %#v", provider)
				}
				provider.execution = backend.BootAbsent
				if err := service.Recover(t.Context(), machine.ID); err != nil {
					t.Fatal(err)
				}
				saved, err = store.Resolve(t.Context(), machine.ID)
				if err != nil {
					t.Fatal(err)
				}
				if saved.State != domain.MachineStopped || saved.BootIntent != nil || provider.starts != 0 {
					t.Fatal("guest shutdown replayed completed boot")
				}
			})
		}
	}
}

func TestPausedBootWithLostResumeAcknowledgementIsAdopted(t *testing.T) {
	store := state.MustNew(t.TempDir())
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
		BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}, Accelerator: "auto"},
		Runtime:    &domain.Runtime{Generation: "same-generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	lost := errors.New("resume acknowledgement lost")
	provider := &durableBootBackend{execution: backend.BootPaused, resumeErr: lost}
	service := NewMachineService(store, nil, provider, nil)
	if err := service.Recover(t.Context(), machine.ID); !errors.Is(err, lost) {
		t.Fatalf("lost original cause: %v", err)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if provider.resumeOptions.DeviceStateDirectory != store.Dir() {
		t.Fatalf("recovery lost catalog: %+v", provider.resumeOptions)
	}
	if saved.BootIntent == nil || saved.State != domain.MachineStopped {
		t.Fatal("failed attempt consumed intent")
	}
	if err := service.Recover(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent != nil || saved.State != domain.MachineRunning || provider.resumes != 1 || provider.starts != 0 {
		t.Fatalf("did not adopt resumed generation: %#v", saved)
	}
}

type bootCommitFailureStore struct {
	*state.Store
	fail    bool
	failure error
}

func (s *bootCommitFailureStore) CompleteBoot(ctx context.Context, id, intentID string, update func(*domain.Machine) error) (domain.Machine, error) {
	return s.Store.CompleteBoot(ctx, id, intentID, func(m *domain.Machine) error {
		if err := update(m); err != nil {
			return err
		}
		if s.fail && m.State == domain.MachineRunning && m.BootIntent == nil {
			s.fail = false
			return s.failure
		}
		return nil
	})
}

func TestBootCompletionCommitFailureRetainsSameGeneration(t *testing.T) {
	base := state.MustNew(t.TempDir())
	defer func() {
		if err := base.Close(); err != nil {
			t.Error(err)
		}
	}()
	machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped, BootSetting: testNetworkSetting(true),
		BootIntent: &domain.BootIntent{ID: "accepted", SettingID: "test-selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}, Accelerator: "auto"},
		Runtime:    &domain.Runtime{Generation: "same-generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
	if err := base.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("completion transaction failed")
	store := &bootCommitFailureStore{Store: base, fail: true, failure: failure}
	provider := &durableBootBackend{execution: backend.BootExecuting}
	service := NewMachineService(store, nil, provider, nil)
	if err := service.Recover(t.Context(), machine.ID); !errors.Is(err, failure) {
		t.Fatalf("commit cause lost: %v", err)
	}
	saved, err := base.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent == nil || saved.BootSetting == nil || saved.Runtime.Generation != "same-generation" {
		t.Fatal("failed commit consumed intent or locator")
	}
	provider.observationErr = errors.New("QMP temporarily unavailable")
	if err := service.Recover(t.Context(), machine.ID); !errors.Is(err, provider.observationErr) {
		t.Fatalf("observation cause lost: %v", err)
	}
	provider.observationErr = nil
	if err := service.Recover(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	saved, err = base.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent != nil || saved.BootSetting != nil || saved.Runtime.Generation != "same-generation" || provider.starts != 0 || provider.kills != 0 {
		t.Fatalf("completion duplicated runtime: %#v", saved)
	}
}

func TestObstructedIntentWithoutRuntimeDoesNotLaunch(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
		BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, Obstruction: "legacy interrupted launch has no reserved boot source"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	provider := &durableBootBackend{}
	err := NewMachineService(store, nil, provider, nil).Recover(t.Context(), machine.ID)
	want := "accepted boot is obstructed\n  machine: target\n  reason: legacy interrupted launch has no reserved boot source"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if provider.starts != 0 {
		t.Fatal("launched despite obstruction")
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent == nil {
		t.Fatal("lost obstructed intent")
	}
}

func TestFailedResumeRemainsPausedAndRetriesSameGeneration(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
		BootSetting: testNetworkSetting(true),
		BootIntent:  &domain.BootIntent{ID: "accepted", SettingID: "test-selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}},
		Runtime:     &domain.Runtime{Generation: "same-generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("resume transport unavailable")
	provider := &durableBootBackend{execution: backend.BootPaused, remainPaused: true, resumeErr: failure}
	service := NewMachineService(store, nil, provider, nil)
	if err := service.Recover(t.Context(), machine.ID); !errors.Is(err, failure) {
		t.Fatalf("error = %v", err)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent == nil || saved.BootSetting == nil || saved.Runtime.Generation != "same-generation" {
		t.Fatal("paused failure lost intent or runtime")
	}
	provider.remainPaused, provider.resumeErr = false, nil
	if err := service.Recover(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.State != domain.MachineRunning || saved.BootIntent != nil || saved.BootSetting != nil || saved.Runtime.Generation != "same-generation" || provider.starts != 0 || provider.resumes != 2 {
		t.Fatalf("retry did not finish same runtime: %+v", saved)
	}
}

func TestRecoveryAfterMachineDeletionCompletesWithoutBoot(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	provider := &durableBootBackend{}
	if err := NewMachineService(store, nil, provider, nil).Recover(t.Context(), "deleted-machine"); err != nil {
		t.Fatal(err)
	}
	if provider.starts != 0 || provider.resumes != 0 {
		t.Fatal("recovery revived a deleted machine")
	}
}

func TestMediaBootRecoverySharesAttachmentAndIntegrityChecks(t *testing.T) {
	for _, ownerKind := range []string{"bmc", "device"} {
		for _, scenario := range []string{"paused", "corrupt paused", "already executing"} {
			t.Run(ownerKind+"/"+scenario, func(t *testing.T) {
				var store *state.Store
				if ownerKind == "bmc" {
					store, _, _ = newMediaLifecycle(t)
				} else {
					var owner domain.Volume
					store, _, _, owner = deviceBootLifecycle(t)
					v, err := media.NewService(store).Import(t.Context(), owner, bytes.NewBufferString("media"))
					if err != nil {
						t.Fatal(err)
					}
					selection := v.BootSelection()
					if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
						m.BootSetting = &domain.BootSetting{ID: "selected", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootMedia, Media: &selection}}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				machine, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
					intent := bootselection.Reserve(*m, "accepted")
					m.BootIntent = &intent
					m.Runtime = &domain.Runtime{Generation: "original-generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				selected, err := store.ResolveVolume(t.Context(), machine.BootIntent.Option.Media.MediaID)
				if err != nil {
					t.Fatal(err)
				}
				provider := &durableBootBackend{execution: backend.BootPaused}
				if scenario != "paused" {
					if err := os.Chmod(selected.Path, 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(selected.Path, bytes.Repeat([]byte("x"), int(selected.SizeBytes)), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "already executing" {
					provider.execution = backend.BootExecuting
				}
				err = NewMachineService(store, nil, provider, nil).Recover(t.Context(), "target")
				saved, readErr := store.Resolve(t.Context(), "target")
				if readErr != nil {
					t.Fatal(readErr)
				}
				if scenario == "corrupt paused" {
					if !diagnostic.IsCode(err, diagnostic.CodeCorrupt) || provider.resumes != 0 || saved.BootIntent == nil {
						t.Fatalf("corrupt media resumed: %v %+v", err, saved)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if saved.State != domain.MachineRunning || saved.BootIntent != nil || saved.Runtime.Generation != "original-generation" || provider.starts != 0 {
					t.Fatalf("recovery replayed boot: %+v", saved)
				}
				if scenario == "paused" {
					if provider.resumes != 1 || provider.resumeOptions.BootMedia == nil || provider.resumeOptions.BootMedia.VolumeID != selected.ID || provider.resumeOptions.BootMedia.Path != selected.Path || !provider.resumeOptions.BootMedia.ReadOnly {
						t.Fatalf("shared attachment lost: %+v", provider.resumeOptions)
					}
				} else if provider.resumes != 0 {
					t.Fatal("executing generation resumed twice")
				}
			})
		}
	}
}

// A provider may lose its original process between resume and the second
// observation. Recovery must validate that evidence again before consuming intent.
type postResumeIdentityBackend struct {
	durableBootBackend
	after domain.ProcessIdentity
}

func (b *postResumeIdentityBackend) ObserveBoot(ctx context.Context, machine domain.Machine) (backend.BootObservation, error) {
	observation, err := b.durableBootBackend.ObserveBoot(ctx, machine)
	if err != nil {
		return backend.BootObservation{}, err
	}
	if b.resumes != 0 {
		observation.Identity = b.after
	}
	return observation, nil
}

func TestBootRecoveryRechecksIdentityAfterResume(t *testing.T) {
	for _, test := range []struct {
		name      string
		identity  domain.ProcessIdentity
		wantError string
	}{
		{name: "same process", identity: domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "host"}},
		{name: "recycled PID", identity: domain.ProcessIdentity{PID: 42, StartTime: 101, HostBootID: "host"}, wantError: "accepted boot process identity changed"},
		{name: "different host boot", identity: domain.ProcessIdentity{PID: 42, StartTime: 100, HostBootID: "new-host"}, wantError: "accepted boot process identity changed"},
		{name: "incomplete identity", wantError: "accepted boot process identity is incomplete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
				BootSetting: testNetworkSetting(true),
				Runtime:     &domain.Runtime{Generation: "generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
			intent := bootselection.Reserve(machine, "accepted")
			machine.BootIntent = &intent
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			provider := &postResumeIdentityBackend{durableBootBackend: durableBootBackend{execution: backend.BootPaused}, after: test.identity}
			service := NewMachineService(store, nil, provider, nil)
			err := service.Recover(t.Context(), machine.ID)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("recovery error = %v, want %q", err, test.wantError)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			saved, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if test.wantError != "" {
				if saved.State != domain.MachineStopped || saved.BootIntent == nil || saved.BootIntent.ID != intent.ID || saved.BootSetting == nil || saved.Runtime.Generation != machine.Runtime.Generation {
					t.Fatalf("untrusted resumed process consumed accepted intent: %+v", saved)
				}
			} else if saved.State != domain.MachineRunning || saved.BootIntent != nil || saved.BootSetting != nil {
				t.Fatalf("valid resumed process did not complete: %+v", saved)
			}
		})
	}
}

func TestRecoverAcknowledgesOnlyBootReservation(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%v", legacy), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			store := state.MustNew(dir)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			m := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped}
			if err := store.Add(ctx, m); err != nil {
				t.Fatal(err)
			}
			op := domain.PowerOperation{ID: "restart", Action: domain.PowerActionForceRestart, Status: domain.PowerOperationAccepted, SourceBMCMachineID: m.ID, TargetMachineID: m.ID, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			if err := store.AddPowerOperation(ctx, op); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(ctx, m.ID, func(current *domain.Machine) error {
				current.DesiredState = domain.MachineRunning
				current.BootIntent = &domain.BootIntent{ID: op.ID, PowerOperationID: op.ID, Force: true, Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, Accelerator: "auto"}
				current.Runtime = &domain.Runtime{Generation: "replacement", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			owned, err := store.MachineDesiredRevision(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(ctx, m.ID, func(current *domain.Machine) error { current.DesiredState = domain.MachineFrozen; return nil }); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("interrupted completion")
			provider := &durableBootBackend{execution: backend.BootExecuting}
			first := NewMachineService(&bootCommitFailureStore{Store: store, fail: true, failure: failure}, nil, provider, nil)
			if err := first.Recover(ctx, m.ID); !errors.Is(err, failure) {
				t.Fatalf("first recovery: %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			if legacy {
				// Migration 72 leaves pre-existing reservations without an admission revision.
				if _, err := db.ExecContext(ctx, "UPDATE machine_boot_intents SET reconcile_revision=NULL"); err != nil {
					t.Fatal(err)
				}
				owned = 0
			}
			store = state.MustNew(dir)
			if err := NewMachineService(store, nil, provider, nil).Recover(ctx, m.ID); err != nil {
				t.Fatal(err)
			}
			var ack, desired int64
			if err := db.QueryRowContext(ctx, "SELECT reconciled_revision,desired_revision FROM machines WHERE id=?", m.ID).Scan(&ack, &desired); err != nil {
				t.Fatal(err)
			}
			saved, err := store.Resolve(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			finished, err := store.PowerOperation(ctx, op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if ack != owned || desired <= ack || saved.DesiredState != domain.MachineFrozen || saved.LastObservedState != domain.MachineRunning || saved.LastReconciledAt == nil || finished.Status != domain.PowerOperationSucceeded {
				t.Fatalf("after recovery: ack=%d want=%d desired revision=%d desired=%s observed=%s timestamp=%v operation=%s", ack, owned, desired, saved.DesiredState, saved.LastObservedState, saved.LastReconciledAt, finished.Status)
			}
		})
	}
}
