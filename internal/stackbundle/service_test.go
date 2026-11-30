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
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/state"
)

type testRuntime struct {
	expectedBandwidth uint64
	paused            bool
	fail              bool
}

func (*testRuntime) RunningVersion(context.Context, domain.Machine) (string, error) {
	return "test-qemu", nil
}

func (*testRuntime) LaunchVersion(context.Context, domain.Machine) (string, error) {
	return "test-qemu", nil
}
func (r *testRuntime) CaptureDisk(_ context.Context, m domain.Machine, parent, path string) error {
	if !r.paused || parent == "" {
		return errors.New("capture must follow the group pause and preserve its parent")
	}
	return os.WriteFile(path, []byte("disk:"+m.Name+"\nbacking:"+parent), 0600)
}
func (r *testRuntime) SaveExecution(_ context.Context, m domain.Machine, path string, bandwidth uint64) error {
	if r.expectedBandwidth != 0 && bandwidth != r.expectedBandwidth {
		return errors.New("incorrect migration bandwidth")
	}
	if bandwidth == 0 {
		return errors.New("missing migration bandwidth")
	}
	if r.fail {
		return errors.New("capture failed")
	}
	return os.WriteFile(path, []byte("ram:"+m.Name), 0600)
}
func fixture(t *testing.T) (Service, string, *testRuntime) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "stack.yaml")
	if err := os.WriteFile(source, []byte("version: '0.6'\nname: cluster\nvms: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "cluster", Source: source}); err != nil {
		t.Fatal(err)
	}
	parent := fixtureBase(t, store)
	for _, name := range []string{"one", "two", "three"} {
		m := domain.Machine{Image: "base", BackingImageID: parent.ID, BackingImageHash: parent.Hash, ID: name, Name: name, Stack: "cluster", Arch: "x86_64", DiskPath: "/source/disk", State: domain.MachineRunning, Runtime: &domain.Runtime{}}
		if err := store.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &testRuntime{}
	s := Service{Disks: overlayDisks{}, Store: store, Runtime: runtime}
	s.WithFrozen = func(ctx context.Context, ids []string, fn func([]domain.Machine) error) error {
		if len(ids) != 3 {
			return errors.New("missing stack member")
		}
		machines := make([]domain.Machine, 0, len(ids))
		for _, id := range ids {
			m, err := store.Update(ctx, id, func(m *domain.Machine) error { m.State = domain.MachineFrozen; return nil })
			if err != nil {
				return err
			}
			machines = append(machines, m)
		}
		runtime.paused = true
		return fn(machines)
	}
	return s, filepath.Join(t.TempDir(), "bundle"), runtime
}
func TestFreezeAndRestoreAllMachinesBeforeResume(t *testing.T) {
	s, path, _ := fixture(t)
	layout, err := pciplan.Plan("one", []pciplan.Device{{ID: "root-disk"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error { m.Hardware = layout; m.PrimaryDisk.Controller = "nvme"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	bundle, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Machines) != 3 {
		t.Fatal("missing chunks")
	}
	destination := state.MustNew(t.TempDir())
	if err := os.MkdirAll(filepath.Join(destination.Dir(), "machines"), 0700); err != nil {
		t.Fatal(err)
	}
	s.Store = destination
	fixtureBase(t, s.Store)
	var events []string
	s.RestoreMachine = func(_ context.Context, id, path, accelerator string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if string(data) != "ram:"+id {
			return errors.New("wrong execution state")
		}
		if id == "one" {
			restored, err := destination.Resolve(t.Context(), id)
			if err != nil {
				return err
			}
			if restored.PrimaryDisk.Controller != "nvme" {
				return errors.New("restore changed disk controller")
			}
			if !reflect.DeepEqual(restored.Hardware, layout) {
				return errors.New("restore changed persisted PCI layout")
			}
		}
		events = append(events, "load:"+id)
		return nil
	}
	s.UnfreezeMachine = func(_ context.Context, id string) (domain.Machine, error) {
		events = append(events, "resume:"+id)
		return domain.Machine{}, nil
	}
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	want := []string{"load:one", "load:three", "load:two", "resume:one", "resume:three", "resume:two"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events %v", events)
	}
	if err := s.Restore(t.Context(), path); err == nil {
		t.Fatal("overwrote restored stack")
	}
}
func TestFailedFreezeDoesNotPublish(t *testing.T) {
	s, path, r := fixture(t)
	r.fail = true
	if err := s.Freeze(t.Context(), "cluster", path); err == nil {
		t.Fatal("accepted failed capture")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published incomplete bundle: %v", err)
	}
	machines, err := s.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range machines {
		if m.State != domain.MachineFrozen {
			t.Fatal("resumed on error")
		}
	}
}
func TestCorruptBundleRejectedBeforeMutation(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "cluster", "one", "execution.bin"), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(t.TempDir())
	s.Store = store
	if err := s.Restore(t.Context(), path); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("error %v", err)
	}
	machines, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(machines) != 0 {
		t.Fatal("mutated before verification")
	}
}
func TestBundleTraversalRejected(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := b.Machines["one"]
	f := m.Files["execution.bin"]
	f.Path = "../outside"
	m.Files["execution.bin"] = f
	b.Machines["one"] = m
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(t.Context(), path); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestRestoreCopyFailureRemovesUnregisteredStorage(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	s.WithClaims = func(ctx context.Context, ids []string, action func(context.Context) error) error {
		if err := os.Remove(filepath.Join(path, "cluster", "one", "execution.bin")); err != nil {
			return err
		}
		return action(ctx)
	}
	if err := s.Restore(t.Context(), path); err == nil {
		t.Fatal("accepted a removed chunk")
	}
	if _, err := os.Stat(filepath.Join(s.Store.Dir(), "machines", "one")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("left unregistered machine storage: %v", err)
	}
}

func TestTPMCheckpointRequiresAndPreservesIdentityFiles(t *testing.T) {
	s, path, _ := fixture(t)
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error { m.TPM = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err == nil {
		t.Fatal("accepted missing TPM state")
	}
	dir := filepath.Join(s.Store.Dir(), "machines", "one", "tpm")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tpm2-00.permall", "vmctl-manufactured.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("original TPM identity"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := b.Machines["one"]
	if !m.Spec.TPM {
		t.Fatal("lost TPM configuration")
	}
	for _, name := range []string{"tpm/tpm2-00.permall", "tpm/vmctl-manufactured.json"} {
		if _, ok := m.Files[name]; !ok {
			t.Fatalf("missing %s", name)
		}
	}
	delete(m.Files, "tpm/tpm2-00.permall")
	b.Machines["one"] = m
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(t.Context(), path); err == nil {
		t.Fatal("accepted bundle with missing TPM identity")
	}
}

func TestBundleRetainsStackYAMLAndFirmwareReference(t *testing.T) {
	s, path, _ := fixture(t)
	registration, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	yaml := []byte("version: '0.6'\nname: cluster\nvms:\n  one:\n    firmware: /stack/firmware.fd\n")
	if err := os.WriteFile(registration.Source, yaml, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error { m.Firmware = "/stack/firmware.fd"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(registration.Source); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(path, "stack.yaml"))
	if err != nil || string(actual) != string(yaml) {
		t.Fatalf("stack YAML: %q, %v", actual, err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	s.RestoreMachine = func(ctx context.Context, id, execution, accelerator string) error {
		m, err := s.Store.Resolve(ctx, id)
		if err != nil {
			return err
		}
		if id == "one" && m.Firmware != "/stack/firmware.fd" {
			t.Fatalf("firmware reference changed: %q", m.Firmware)
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	restored, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	if restored.Source != filepath.Join(path, "stack.yaml") || restored.SourceDigest == "" {
		t.Fatalf("restored registration: %+v", restored)
	}
}

func TestBundleRejectsChangedStackYAMLBeforeRestore(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "stack.yaml"), []byte("name: changed"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	s.RestoreMachine = func(context.Context, string, string, string) error {
		t.Fatal("started restore before validating YAML")
		return nil
	}
	if err := s.Restore(t.Context(), path); err == nil {
		t.Fatal("accepted changed stack YAML")
	}
	machines, err := s.Store.List(t.Context())
	if err != nil || len(machines) != 0 {
		t.Fatalf("restore mutated catalog: %v, %v", machines, err)
	}
}

func TestFreezeRejectsChangedDeployedManifestBeforePause(t *testing.T) {
	s, path, runtime := fixture(t)
	registration, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	registration.SourceDigest = "sha256:not-the-deployed-manifest"
	if err := s.Store.UpsertStackRegistration(t.Context(), registration); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err == nil || !strings.Contains(err.Error(), "differs from the deployed manifest") {
		t.Fatalf("error: %v", err)
	}
	if runtime.paused {
		t.Fatal("paused before checking stack YAML")
	}
}

func TestReadLegacyBundleWithoutStackYAML(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	b.StackYAML = nil
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(path, "stack.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(t.Context(), path); err != nil {
		t.Fatal(err)
	}
}

type upgradedRuntime struct{ *testRuntime }

func (*upgradedRuntime) LaunchVersion(context.Context, domain.Machine) (string, error) {
	return "new-installed-qemu", nil
}

func TestCaptureRecordsRunningVersionAfterUpgrade(t *testing.T) {
	s, path, runtime := fixture(t)
	s.Runtime = &upgradedRuntime{runtime}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for name, machine := range b.Machines {
		if machine.QEMUVersion != "test-qemu" {
			t.Fatalf("%s mislabeled with installed version %q", name, machine.QEMUVersion)
		}
	}

	destination := state.MustNew(t.TempDir())
	fixtureBase(t, destination)
	s.Store = destination
	err = s.Restore(t.Context(), path)
	if err == nil || !strings.Contains(err.Error(), "restore requires the captured QEMU version") || !strings.Contains(err.Error(), "expected test-qemu, found new-installed-qemu") {
		t.Fatalf("old checkpoint accepted after upgrade: %v", err)
	}
	machines, err := destination.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(machines) != 0 {
		t.Fatal("version rejection registered machines")
	}
}

type selectingRuntime struct {
	*testRuntime
	selectedID      string
	selectedVersion string
}

func (r *selectingRuntime) SelectRestoreRuntime(_ context.Context, m domain.Machine, version, id string, legacy bool) (domain.Machine, error) {
	r.selectedID = id
	r.selectedVersion = version
	if legacy {
		return m, errors.New("unexpected legacy override for a build-ID checkpoint")
	}
	m.QEMU = &domain.QEMURuntime{BuildID: id, Version: version, Directory: "/destination/runtime"}
	return m, nil
}
func (r *selectingRuntime) LaunchVersion(_ context.Context, m domain.Machine) (string, error) {
	if m.QEMU == nil || m.QEMU.Directory != "/destination/runtime" {
		return "", errors.New("restore used the source host runtime path")
	}
	return m.QEMU.Version, nil
}
func TestRestoreSelectsAndPersistsCheckpointBuild(t *testing.T) {
	s, path, r := fixture(t)
	id := strings.Repeat("a", 64)
	for _, name := range []string{"one", "two", "three"} {
		if _, err := s.Store.Update(t.Context(), name, func(m *domain.Machine) error {
			m.Runtime.QEMU = &domain.QEMURuntime{BuildID: id, Version: "test-qemu", Directory: "/source/runtime"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	destination := state.MustNew(t.TempDir())
	fixtureBase(t, destination)
	s.Store = destination
	selected := &selectingRuntime{testRuntime: r}
	s.Runtime = selected
	s.RestoreMachine = func(ctx context.Context, name, execution, accelerator string) error {
		m, err := destination.Resolve(ctx, name)
		if err != nil {
			return err
		}
		if m.QEMU == nil || m.QEMU.BuildID != id || m.QEMU.Directory != "/destination/runtime" {
			return errors.New("selected identity was lost before restore")
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(WithLegacyRuntimeOverride(t.Context()), path); err != nil {
		t.Fatal(err)
	}
	if selected.selectedID != id || selected.selectedVersion != "test-qemu" {
		t.Fatalf("restore selected %#v", selected)
	}
}

func TestExplicitLegacyOverrideAcceptsMislabeledDeviceLessBundle(t *testing.T) {
	s, path, r := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	s.Runtime = &upgradedRuntime{r}
	s.RestoreMachine = func(context.Context, string, string, string) error { return nil }
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(WithLegacyRuntimeOverride(t.Context()), path); err != nil {
		t.Fatal(err)
	}
}
