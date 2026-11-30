// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func legacyFixture(t *testing.T) (Service, string, *testRuntime) {
	t.Helper()
	s, path, r := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	b.Version = 1
	for name, m := range b.Machines {
		m.BaseImage = ""
		file := m.Files["disk.qcow2"]
		full := filepath.Join(path, file.Path)
		if err := os.Chmod(full, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("legacy disk:"+name), 0600); err != nil {
			t.Fatal(err)
		}
		file, err = describeFile(t.Context(), path, file.Path)
		if err != nil {
			t.Fatal(err)
		}
		m.Files["disk.qcow2"] = file
		b.Machines[name] = m
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return s, path, r
}

func TestRepairCheckpointPreservesRuntimeAndRejectsConflicts(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "repair", true: "conflicting-member"}[conflict], func(t *testing.T) {
			s, path, _ := legacyFixture(t)
			for _, id := range []string{"one", "two", "three"} {
				if _, err := s.Store.Update(t.Context(), id, func(m *domain.Machine) error {
					m.BackingImageID = ""
					m.BackingImageHash = ""
					m.State = domain.MachineRunning
					if conflict && id == "two" {
						m.Arch = "aarch64"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.Store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = s.RepairCheckpoint(t.Context(), "cluster", path)
			if conflict && err == nil {
				t.Fatal("accepted conflicting checkpoint identity")
			}
			if !conflict && err != nil {
				t.Fatal(err)
			}
			after, err := s.Store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for i, m := range after {
				if !conflict && (m.BackingImageHash == "" || m.BackingImageID == "") {
					t.Fatal("image provenance not recovered")
				}
				if conflict && m.BackingImageHash != "" {
					t.Fatal("partial repair committed")
				}
				m.BackingImageHash = ""
				m.BackingImageID = ""
				if !reflect.DeepEqual(before[i], m) {
					t.Fatal("repair changed guest or runtime fields")
				}
			}
			if !conflict {
				if err := s.RepairCheckpoint(t.Context(), "cluster", path); err != nil {
					t.Fatal("retry not idempotent", err)
				}
			}
		})
	}
}

func TestLegacyRestorePreservesBaseHash(t *testing.T) {
	s, path, _ := legacyFixture(t)
	source, err := s.Store.Resolve(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	s.RestoreMachine = func(ctx context.Context, id, _, _ string) error {
		m, err := s.Store.Resolve(ctx, id)
		if err != nil {
			return err
		}
		if m.BackingImageHash != source.BackingImageHash {
			return errors.New("legacy restore discarded base hash")
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
}

type standaloneCapture struct {
	*testRuntime
	calls   int
	failure error
}

func (r *standaloneCapture) CaptureDisk(ctx context.Context, m domain.Machine, parent, path string) error {
	r.calls++
	if !r.paused {
		return errors.New("captured before pause")
	}
	if parent != "" {
		if r.failure != nil {
			return r.failure
		}
		return toolqemu.ErrStandaloneRoot
	}
	return os.WriteFile(path, []byte("current live disk:"+m.Name), 0600)
}

func TestLegacyCapturePublishesOnlyVerifiedOverlays(t *testing.T) {
	s, path, r := fixture(t)
	legacy := &standaloneCapture{testRuntime: r}
	s.Runtime = legacy
	disks := &recordedOverlayDisks{}
	s.Disks = disks
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	if legacy.calls != 6 {
		t.Fatalf("captures=%d", legacy.calls)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range b.Machines {
		if m.BaseImage == "" {
			t.Fatal("published full-disk snapshot")
		}
		leftovers, err := filepath.Glob(filepath.Join(path, filepath.Dir(m.Files["disk.qcow2"].Path), ".legacy-disk-*"))
		if err != nil || len(leftovers) != 0 {
			t.Fatalf("temporary full capture retained: %v %v", leftovers, err)
		}
	}
	for i, request := range disks.rebases {
		if request.Unsafe != (i%2 == 1) {
			t.Fatalf("unsafe legacy conversion: %+v", request)
		}
	}
}

func TestCaptureDoesNotFallbackForOtherFailures(t *testing.T) {
	s, path, r := fixture(t)
	failure := errors.New("wrong nonempty parent")
	legacy := &standaloneCapture{testRuntime: r, failure: failure}
	s.Runtime = legacy
	if err := s.Freeze(t.Context(), "cluster", path); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if legacy.calls != 1 {
		t.Fatal("unexpected full capture fallback")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed snapshot published")
	}
}

type mismatchedCaptureDisks struct {
	overlayDisks
	full string
}

func (d *mismatchedCaptureDisks) Compare(_ context.Context, full, _ string) error {
	d.full = full
	return errors.New("disk contents differ")
}
func TestLegacyCaptureRejectsMismatchedOverlay(t *testing.T) {
	s, path, r := fixture(t)
	s.Runtime = &standaloneCapture{testRuntime: r}
	disks := &mismatchedCaptureDisks{}
	s.Disks = disks
	if err := s.Freeze(t.Context(), "cluster", path); err == nil {
		t.Fatal("published mismatched overlay")
	}
	if disks.full == "" {
		t.Fatal("comparison not attempted")
	}
	if _, err := os.Stat(filepath.Dir(disks.full)); !os.IsNotExist(err) {
		t.Fatalf("temporary full capture retained: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed snapshot published")
	}
}

func TestRepairCheckpointRollsBackOnLateMembershipConflict(t *testing.T) {
	s, _, _ := fixture(t)
	before, err := s.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	expected := append([]domain.Machine(nil), before...)
	expected = append(expected, domain.Machine{ID: "missing-member"})
	parents := map[string]domain.Image{}
	for _, m := range before {
		parents[m.ID] = domain.Image{ID: "changed-reference", Hash: m.BackingImageHash}
	}
	if err := s.Store.RepairStackCheckpoint(t.Context(), "cluster", expected, parents, nil, nil, nil); err == nil {
		t.Fatal("accepted changed membership")
	}
	after, err := s.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("partial image repair survived rollback")
	}
}

func TestRepairCheckpointRestoresOnlyMatchingDeviceAuthority(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "repair", true: "conflict"}[conflict], func(t *testing.T) {
			s, path, _ := legacyFixture(t)
			d := domain.VirtualDevice{ImageDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ID: "device-one", Name: "cluster/device", Stack: "cluster", Ports: []domain.DevicePort{{Name: "nic", BindingID: "binding-one"}}}
			if err := s.Store.AddDevice(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error {
				m.Devices = []domain.DeviceAttachment{{Name: "device", DeviceID: d.ID, Source: d.Name, Port: "nic", Lifecycle: []string{"observe"}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			devices, err := s.Store.ListDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			b, err := Read(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			original := devices[0]
			if conflict {
				original.Ports[0].BindingID = "different-binding"
			}
			b.Devices = map[string]Device{"device": {Spec: original, Files: map[string]File{}, Policies: map[string]transport.Config{"nic": original.Ports[0].Policy}}}
			data, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			err = s.RepairCheckpoint(t.Context(), "cluster", path)
			if (err != nil) != conflict {
				t.Fatalf("conflict=%v err=%v", conflict, err)
			}
			devices, err = s.Store.ListDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if (devices[0].LifecycleEpoch == "") != conflict {
				t.Fatalf("unexpected lifecycle authority after conflict=%v", conflict)
			}
			if !conflict {
				epoch := devices[0].LifecycleEpoch
				if err := s.RepairCheckpoint(t.Context(), "cluster", path); err != nil {
					t.Fatal(err)
				}
				devices, err = s.Store.ListDevices(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if devices[0].LifecycleEpoch != epoch {
					t.Fatal("repair rotated existing authority")
				}
			}
		})
	}
}

func TestCheckpointRejectsMissingDeviceAuthorityBeforePause(t *testing.T) {
	s, path, r := fixture(t)
	if err := s.Store.AddDevice(t.Context(), domain.VirtualDevice{ID: "device", Name: "cluster/device", Stack: "cluster"}); err != nil {
		t.Fatal(err)
	}
	err := s.Freeze(t.Context(), "cluster", path)
	if err == nil {
		t.Fatal("accepted missing device authority")
	}
	if r.paused {
		t.Fatal("paused stack before validating device authority")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("published invalid checkpoint")
	}
}
