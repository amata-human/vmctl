// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stackbundle

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/state"
)

func mediaFixture(t *testing.T) (Service, string, *testRuntime) {
	t.Helper()
	s, path, r := fixture(t)
	addFixtureMedia(t, s)
	recordFixtureMediaLaunch(t, s)
	return s, path, r
}
func addFixtureMedia(t *testing.T, s Service) {
	t.Helper()
	reg, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(reg.Source, []byte("version: '0.6'\nname: cluster\nvms:\n  two:\n    power_target: one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Store.ConfigurePowerBinding(t.Context(), "two", "one", time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		data := []byte(fmt.Sprintf("immutable-media-%d", i))
		id := fmt.Sprintf("media-%d", i)
		dir := filepath.Join(s.Store.Dir(), "volumes", id)
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "disk.raw")
		if err = os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		v := domain.Volume{ID: id, Name: id, Path: file, Type: domain.VolumeTypeMedia, Phase: domain.VolumeReady, OwnerBMCMachineID: "two", OwnerTargetID: "one", SizeBytes: int64(len(data)), ContentSHA256: fmt.Sprintf("%x", sha256.Sum256(data)), CreatedAt: time.Now()}
		if err = s.Store.AddVolume(t.Context(), v); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Store.InsertMediaVolume(t.Context(), "two", "one", id); err != nil {
			t.Fatal(err)
		}
	}
}
func TestReadOnlyBMCMediaCheckpointRoundtrip(t *testing.T) {
	s, path, _ := mediaFixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	// Exercise protected transport too; private media must not disappear there.
	protected := filepath.Join(t.TempDir(), "protected")
	if err := Protect(t.Context(), path, protected, "test-media-password"); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "plain")
	if err := Unprotect(t.Context(), protected, path, "test-media-password"); err != nil {
		t.Fatal(err)
	}
	destination := state.MustNew(t.TempDir())
	fixtureBase(t, destination)
	s.Store = destination
	s.RestoreMachine = func(ctx context.Context, id, execution, accelerator string) error {
		m, err := destination.Resolve(ctx, id)
		if err != nil {
			return err
		}
		if id != "one" {
			return nil
		}
		if len(m.Volumes) != 2 {
			return fmt.Errorf("restored %d media attachments", len(m.Volumes))
		}
		for i, a := range m.Volumes {
			if a.MediaSlot != i || !a.ReadOnly || a.OwnerBMCID != "two" || a.OwnerTargetID != "one" {
				return fmt.Errorf("lost media identity: slot %d", i)
			}
			v, err := destination.ResolveVolume(ctx, a.VolumeID)
			if err != nil {
				return err
			}
			if a.Path != filepath.Join(destination.Dir(), "volumes", a.VolumeID, "disk.raw") || v.Path != a.Path {
				return fmt.Errorf("media path not relocated")
			}
			data, err := os.ReadFile(a.Path)
			if err != nil {
				return err
			}
			if string(data) != fmt.Sprintf("immutable-media-%d", i) {
				return fmt.Errorf("media bytes changed")
			}
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
}

func TestBMCMediaPreflightRejectsChangedContentAndOutsideOwner(t *testing.T) {
	for _, mode := range []string{"content", "owner"} {
		t.Run(mode, func(t *testing.T) {
			s, path, r := mediaFixture(t)
			if mode == "content" {
				if err := os.WriteFile(filepath.Join(s.Store.Dir(), "volumes", "media-0", "disk.raw"), []byte("changed-media-00"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := s.Store.Update(t.Context(), "two", func(m *domain.Machine) error { m.Stack = "outside"; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Freeze(t.Context(), "cluster", path); err == nil || r.paused {
				t.Fatalf("error=%v paused=%v", err, r.paused)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("published rejected snapshot")
			}
		})
	}
}
func TestBMCMediaRejectsTamperedMetadata(t *testing.T) {
	s, path, _ := mediaFixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(path, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"hash", "missing", "writable", "slot", "owner", "version"} {
		t.Run(mode, func(t *testing.T) {
			var b Bundle
			if err := json.Unmarshal(original, &b); err != nil {
				t.Fatal(err)
			}
			m := b.Machines["one"]
			switch mode {
			case "hash":
				v := b.Media["media-0"]
				v.Spec.ContentSHA256 = strings.Repeat("0", 64)
				b.Media["media-0"] = v
			case "missing":
				delete(b.Media, "media-0")
			case "writable":
				m.Spec.Volumes[0].ReadOnly = false
			case "slot":
				m.Spec.Volumes[1].MediaSlot = 0
			case "owner":
				m.Spec.Volumes[0].OwnerBMCID = "three"
			case "version":
				b.Version = 3
			}
			b.Machines["one"] = m
			data, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = Read(t.Context(), path); err == nil {
				t.Fatal("accepted invalid media")
			}
		})
	}
}
func TestBMCMediaRestoreRejectsStorageConflictBeforeRegistration(t *testing.T) {
	s, path, _ := mediaFixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	dir := filepath.Join(s.Store.Dir(), "volumes", "media-0")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	err := s.Restore(t.Context(), path)
	if err == nil || !strings.Contains(err.Error(), "restore virtual media storage already exists") {
		t.Fatal(err)
	}
	all, err := s.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Fatal("registered guests before conflict validation")
	}
}

func TestBMCMediaRejectsPendingHardwareBeforePause(t *testing.T) {
	s, path, r := mediaFixture(t)
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error {
		m.Runtime.Hardware = &pciplan.Layout{Version: 1}
		m.Runtime.VolumeAttachments = &domain.RuntimeVolumeAttachments{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err := s.Freeze(t.Context(), "cluster", path)
	want := "checkpoint media differs from the running launch\n  machine: one\n  hint: restart the machine to apply media changes before taking a checkpoint"
	if err == nil || err.Error() != want || r.paused {
		t.Fatalf("error=%v paused=%v", err, r.paused)
	}
}

func TestBMCMediaEjectedCheckpointRoundtrip(t *testing.T) {
	s, path, _ := mediaFixture(t)
	if _, err := s.Store.EjectMediaVolume(t.Context(), "two", "one", "media-0"); err != nil {
		t.Fatal(err)
	}
	recordFixtureMediaLaunch(t, s)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	s.RestoreMachine = func(context.Context, string, string, string) error { return nil }
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	v, err := s.Store.ResolveVolume(t.Context(), "media-0")
	if err != nil {
		t.Fatal(err)
	}
	if v.AttachedMachineID != "" {
		t.Fatal("ejected media became inserted")
	}
	data, err := os.ReadFile(v.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "immutable-media-0" {
		t.Fatal("lost ejected media bytes")
	}
	m, err := s.Store.Resolve(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Volumes) != 1 || m.Volumes[0].VolumeID != "media-1" || m.Volumes[0].MediaSlot != 1 {
		t.Fatalf("lost sparse media slot: %+v", m.Volumes)
	}
}

func TestBMCMediaRejectsAttachmentChangeBeforePause(t *testing.T) {
	s, path, _ := mediaFixture(t)
	freeze := s.WithFrozen
	s.WithFrozen = func(ctx context.Context, ids []string, fn func([]domain.Machine) error) error {
		if _, err := s.Store.EjectMediaVolume(ctx, "two", "one", "media-0"); err != nil {
			return err
		}
		return freeze(ctx, ids, fn)
	}
	err := s.Freeze(t.Context(), "cluster", path)
	if err == nil || !strings.Contains(err.Error(), "virtual media attachments changed before pause") {
		t.Fatalf("error=%v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("published changed snapshot: %v", err)
	}
}

func TestCheckpointInvalidMachineDiagnostic(t *testing.T) {
	err := validateMachine(domain.Machine{ID: "one", Name: "one"})
	want := "machine configuration cannot be checkpointed\n  system error: machine one: requires valid non-reserved identifiers and a root disk"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v", err)
	}
}

func recordFixtureMediaLaunch(t *testing.T, s Service) {
	t.Helper()
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error {
		m.Runtime.VolumeAttachments = &domain.RuntimeVolumeAttachments{Volumes: append([]domain.VolumeAttachment(nil), m.Volumes...)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBMCMediaRejectsSameIDsReinsertedInReverseOrder(t *testing.T) {
	s, path, runtime := mediaFixture(t)
	for _, id := range []string{"media-0", "media-1"} {
		if _, err := s.Store.EjectMediaVolume(t.Context(), "two", "one", id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"media-1", "media-0"} {
		if _, err := s.Store.InsertMediaVolume(t.Context(), "two", "one", id); err != nil {
			t.Fatal(err)
		}
	}
	err := s.Freeze(t.Context(), "cluster", path)
	want := "checkpoint media differs from the running launch\n  machine: one\n  hint: restart the machine to apply media changes before taking a checkpoint"
	if err == nil || err.Error() != want || runtime.paused {
		t.Fatalf("error=%v paused=%v", err, runtime.paused)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("published rejected snapshot: %v", err)
	}
}

func TestBMCMediaRejectsMissingLaunchEvidence(t *testing.T) {
	for _, hardware := range []bool{false, true} {
		t.Run(fmt.Sprint(hardware), func(t *testing.T) {
			s, path, runtime := mediaFixture(t)
			if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error {
				m.Runtime.VolumeAttachments = nil
				if hardware {
					m.Runtime.Hardware = &pciplan.Layout{Version: 1, Devices: []pciplan.Assignment{{ID: "volume:media-0"}, {ID: "volume:media-1"}}}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			err := s.Freeze(t.Context(), "cluster", path)
			want := "checkpoint media launch evidence is unavailable\n  machine: one\n  hint: restart the machine to record its media attachments before taking a checkpoint"
			if err == nil || err.Error() != want || runtime.paused {
				t.Fatalf("error=%v paused=%v", err, runtime.paused)
			}
		})
	}
}

func TestRelayerPreservesBMCMedia(t *testing.T) {
	s, input, _ := mediaFixture(t)
	if _, err := s.Store.EjectMediaVolume(t.Context(), "two", "one", "media-1"); err != nil {
		t.Fatal(err)
	}
	recordFixtureMediaLaunch(t, s)
	if err := s.Freeze(t.Context(), "cluster", input); err != nil {
		t.Fatal(err)
	}
	before, err := Read(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "overlay")
	if err := s.Relayer(t.Context(), input, output); err != nil {
		t.Fatal(err)
	}
	got, err := Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != Version || !reflect.DeepEqual(before, got) {
		t.Fatal("checkpoint metadata changed")
	}
	for id, media := range got.Media {
		data, err := os.ReadFile(filepath.Join(output, media.File.Path))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "immutable-"+id {
			t.Fatalf("media content changed: %s", data)
		}
	}
	original, err := Read(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, original) {
		t.Fatal("source changed")
	}
}

func addEjectedInventoryMedia(t *testing.T, s Service, id string) {
	t.Helper()
	data := []byte("ejected inventory media")
	path := filepath.Join(s.Store.Dir(), "volumes", id, "disk.raw")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	v := domain.Volume{ID: id, Name: id, Path: path, Type: domain.VolumeTypeMedia, Phase: domain.VolumeReady, OwnerBMCMachineID: "two", OwnerTargetID: "one", SizeBytes: int64(len(data)), ContentSHA256: fmt.Sprintf("%x", sha256.Sum256(data)), CreatedAt: time.Now()}
	if err := s.Store.AddVolume(t.Context(), v); err != nil {
		t.Fatal(err)
	}
}

func TestFrozenMediaValidatesCompleteInventory(t *testing.T) {
	for _, change := range []string{"added", "first", "removed", "replaced", "changed", "unchanged", "unrelated"} {
		t.Run(change, func(t *testing.T) {
			s, _, _ := fixture(t)
			if err := s.Store.ConfigurePowerBinding(t.Context(), "two", "one", time.Now()); err != nil {
				t.Fatal(err)
			}
			if change != "first" {
				addEjectedInventoryMedia(t, s, "ejected")
			}
			machines, err := s.Store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			b := Bundle{Stack: domain.StackRegistration{Name: "cluster"}, Machines: map[string]Machine{}}
			for _, m := range machines {
				b.Machines[m.Name] = Machine{Spec: m}
			}
			if err := s.collectMedia(t.Context(), &b); err != nil {
				t.Fatal(err)
			}
			id := "ejected"
			wantChange := change
			switch change {
			case "added", "first":
				id = "new-media"
				wantChange = "added"
				addEjectedInventoryMedia(t, s, id)
			case "unrelated":
				v, err := s.Store.ResolveVolume(t.Context(), "ejected")
				if err != nil {
					t.Fatal(err)
				}
				v.ID, v.Name = "unrelated", "unrelated"
				v.Path = filepath.Join(s.Store.Dir(), "volumes", v.ID, "disk.raw")
				v.OwnerBMCMachineID, v.OwnerTargetID = "outside-bmc", "outside-target"
				for _, id := range []string{v.OwnerBMCMachineID, v.OwnerTargetID} {
					if err := s.Store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.Store.ConfigurePowerBinding(t.Context(), v.OwnerBMCMachineID, v.OwnerTargetID, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := s.Store.AddVolume(t.Context(), v); err != nil {
					t.Fatal(err)
				}
			case "removed", "replaced", "changed":
				if _, err := s.Store.BeginMediaVolumeRemoval(t.Context(), "two", "one", id); err != nil {
					t.Fatal(err)
				}
				if change == "removed" || change == "replaced" {
					if err := s.Store.RemoveDeletingVolume(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
			}
			if change == "replaced" {
				addEjectedInventoryMedia(t, s, "replacement")
				wantChange = "removed"
			}
			err = s.validateFrozenMedia(t.Context(), b, machines)
			if change == "unchanged" || change == "unrelated" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			want := "virtual media inventory changed during checkpoint preparation\n  volume: " + id + "\n  change: " + wantChange + "\n  hint: retry the checkpoint to capture the current media inventory"
			if err == nil || err.Error() != want {
				t.Fatalf("error=%v, want %q", err, want)
			}
		})
	}
}

func TestFreezeRejectsEjectedMediaAddedAfterPreparation(t *testing.T) {
	s, path, _ := mediaFixture(t)
	freeze := s.WithFrozen
	s.WithFrozen = func(ctx context.Context, ids []string, capture func([]domain.Machine) error) error {
		addEjectedInventoryMedia(t, s, "late-upload")
		return freeze(ctx, ids, capture)
	}
	err := s.Freeze(t.Context(), "cluster", path)
	if err == nil || !strings.Contains(err.Error(), "virtual media inventory changed during checkpoint preparation") {
		t.Fatalf("error=%v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("published incomplete snapshot: %v", err)
	}
	if _, err := s.Store.ResolveVolume(t.Context(), "late-upload"); err != nil {
		t.Fatalf("lost uploaded media: %v", err)
	}
}

func TestMediaSnapshotFormatCompatibility(t *testing.T) {
	s, path, _ := mediaFixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if b.Version != Version {
		t.Fatalf("media capture downgraded format: got %d, want %d", b.Version, Version)
	}
	b.Version = mediaVersion
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(t.Context(), path); err != nil {
		t.Fatalf("legacy media snapshot rejected: %v", err)
	}
}
