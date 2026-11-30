// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func addCheckpointPowerTarget(t *testing.T, path string) {
	t.Helper()
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "stack.yaml"), []byte("version: '0.6'\nname: cluster\nvms:\n  one:\n    power_target: two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := describeFile(t.Context(), path, "stack.yaml")
	if err != nil {
		t.Fatal(err)
	}
	b.StackYAML = &f
	b.Stack.SourceDigest = "sha256:" + f.SHA256
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRestorePowerAuthorityBeforeGuests(t *testing.T) {
	s, path, _ := legacyFixture(t)
	addCheckpointPowerTarget(t, path)
	s.Store = state.MustNew(t.TempDir())
	calls := 0
	s.RestoreMachine = func(ctx context.Context, id, path, accelerator string) error {
		bindings, err := s.Store.ListPowerBindings(ctx)
		if err != nil {
			return err
		}
		if len(bindings) != 1 || bindings[0].BMCMachineID != "one" || bindings[0].TargetMachineID != "two" {
			t.Fatalf("guest started without power authority: %+v", bindings)
		}
		machine, err := s.Store.Resolve(ctx, id)
		if err != nil {
			return err
		}
		if machine.Image != "base" {
			t.Fatalf("restored image reference = %q", machine.Image)
		}
		calls++
		return nil
	}
	s.UnfreezeMachine = func(ctx context.Context, id string) (domain.Machine, error) { return s.Store.Resolve(ctx, id) }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("restored %d guests", calls)
	}
}

func TestRepairCheckpointPowerBindings(t *testing.T) {
	for _, mode := range []string{"missing", "conflict", "tampered"} {
		t.Run(mode, func(t *testing.T) {
			s, path, _ := legacyFixture(t)
			addCheckpointPowerTarget(t, path)
			if mode == "conflict" {
				if err := s.Store.ConfigurePowerBinding(t.Context(), "one", "three", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "tampered" {
				if err := os.WriteFile(filepath.Join(path, "stack.yaml"), []byte("vms: {}\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.Store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = s.RepairCheckpoint(t.Context(), "cluster", path)
			if mode != "missing" {
				if err == nil {
					t.Fatal("accepted conflicting or tampered checkpoint")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			bindings, err := s.Store.ListPowerBindings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(bindings) != 1 || bindings[0].TargetMachineID != "two" {
				t.Fatalf("bindings: %+v", bindings)
			}
			if err := s.RepairCheckpoint(t.Context(), "cluster", path); err != nil {
				t.Fatal(err)
			}
			again, err := s.Store.ListPowerBindings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(bindings, again) {
				t.Fatal("repeat repair changed binding")
			}
			after, err := s.Store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("power repair changed machines")
			}
		})
	}
}

func TestRepairCheckpointRestoresImageReference(t *testing.T) {
	s, path, _ := legacyFixture(t)
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error { m.Image = m.DiskPath; return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := s.Store.Resolve(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RepairCheckpoint(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	after, err := s.Store.Resolve(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	if after.Image != "base" {
		t.Fatalf("image reference: %q", after.Image)
	}
	after.Image = before.Image
	if !reflect.DeepEqual(before, after) {
		t.Fatal("repair changed runtime or disks")
	}
}
