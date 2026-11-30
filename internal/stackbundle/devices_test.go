// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stackbundle

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type deviceRuntime struct {
	*testRuntime
	frozen int
}

func (r *deviceRuntime) FreezeDevices(_ context.Context, _ domain.Machine) error {
	if !r.paused {
		return errors.New("device freeze preceded CPU barrier")
	}
	r.frozen++
	return nil
}
func (r *deviceRuntime) CaptureDisk(ctx context.Context, m domain.Machine, parent, path string) error {
	if r.frozen != 3 {
		return errors.New("disk capture preceded device barrier")
	}
	return r.testRuntime.CaptureDisk(ctx, m, parent, path)
}

func deviceCheckpointFixture(t *testing.T) (Service, string, map[string]deviceartifact.Entry) {
	t.Helper()
	s, path, runtime := fixture(t)
	s.Runtime = &deviceRuntime{testRuntime: runtime}
	source := t.TempDir()
	packages := make(map[string]deviceartifact.Entry)
	s.ResolveDevicePackage = func(_ context.Context, digest string) (deviceartifact.Entry, error) {
		entry, ok := packages[digest]
		if !ok {
			return entry, os.ErrNotExist
		}
		return entry, nil
	}
	for _, name := range []string{"one", "two", "three"} {
		library := filepath.Join(source, name+".so")
		if err := os.WriteFile(library, []byte("pinned-library-"+name), 0600); err != nil {
			t.Fatal(err)
		}
		d := domain.VirtualDevice{ID: "dev-" + name, Name: "cluster/nic-" + name, Stack: "cluster", Library: library, Descriptor: device.Descriptor{ABI: 2, Name: "nic", Filesystem: true, Ports: map[string]device.PCIInterface{"nic": {Checkpoint: true, PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}}}}, Ports: []domain.DevicePort{{Name: "nic", BindingID: "binding-" + name}}}
		d.Image = "registry.example/devices/nic:latest"
		if name == "three" {
			d.Image = ""
			d.Build = "/original/device-source"
		}
		d.ImageDigest = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name)))
		packages[d.ImageDigest] = deviceartifact.Entry{Digest: d.ImageDigest, LibraryPath: library, Metadata: deviceartifact.Metadata{Device: d.Descriptor}}
		if err := s.Store.AddDevice(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Store.Update(t.Context(), name, func(m *domain.Machine) error {
			m.Devices = []domain.DeviceAttachment{{Name: "nic", DeviceID: d.ID, Source: d.Name, Port: "nic", Library: library, Descriptor: d.Descriptor}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(s.Store.Dir(), "devices", d.ID, "files")
		if err := os.MkdirAll(filepath.Join(dir, "empty"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "identity"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Store.SetStackDeviceLifecycle(t.Context(), "cluster", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	return s, path, packages
}

func TestDeviceCheckpointBarrierStorageAndPackageRestore(t *testing.T) {
	s, path, packages := deviceCheckpointFixture(t)
	assertDeviceStateOnly(t, path)
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if b.Devices["nic-three"].Spec.Build != "/original/device-source" {
		t.Fatal("lost build provenance")
	}
	// A separate cache at the destination supplies code, not the snapshot.
	for digest, entry := range packages {
		contents, err := os.ReadFile(entry.LibraryPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(entry.LibraryPath); err != nil {
			t.Fatal(err)
		}
		entry.LibraryPath = filepath.Join(t.TempDir(), "device.so")
		if err := os.WriteFile(entry.LibraryPath, contents, 0600); err != nil {
			t.Fatal(err)
		}
		packages[digest] = entry
	}
	destination := state.MustNew(t.TempDir())
	s.Store = destination
	fixtureBase(t, s.Store)
	s.RestoreMachine = func(ctx context.Context, id, execution, accelerator string) error {
		devices, err := destination.ListDevices(ctx)
		if err != nil {
			return err
		}
		for _, d := range devices {
			if d.LifecycleEpoch == "" {
				return errors.New("restored device has no lifecycle authority")
			}
		}
		m, err := destination.Resolve(ctx, id)
		if err != nil {
			return err
		}
		bytes, err := os.ReadFile(m.Devices[0].Library)
		if err != nil {
			return err
		}
		if string(bytes) != "pinned-library-"+id {
			return errors.New("device library changed")
		}
		data, err := os.ReadFile(filepath.Join(destination.Dir(), "devices", "dev-"+id, "files", "identity"))
		if err != nil {
			return err
		}
		info, err := os.Stat(filepath.Join(destination.Dir(), "devices", "dev-"+id, "files", "empty"))
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("empty device directory was not restored")
		}
		if string(data) != id {
			return errors.New("device storage changed")
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
}

func assertDeviceStateOnly(t *testing.T, path string) {
	t.Helper()
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range b.Devices {
		if d.Spec.Library != "" || d.Spec.ImageDigest == "" {
			t.Fatalf("invalid reference: %+v", d.Spec)
		}
		for key := range d.Files {
			if !strings.HasPrefix(key, "files/") {
				t.Fatalf("embedded implementation: %s", key)
			}
		}
	}
	for _, m := range b.Machines {
		for _, d := range m.Spec.Devices {
			if d.Library != "" {
				t.Fatalf("captured host library path: %s", d.Library)
			}
		}
	}
	if err := filepath.WalkDir(path, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".so") {
			t.Errorf("embedded device binary: %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceRestorePackagePreflight(t *testing.T) {
	for _, mode := range []string{"missing", "wrong-digest", "wrong-descriptor"} {
		t.Run(mode, func(t *testing.T) {
			s, path, packages := deviceCheckpointFixture(t)
			s.Store = state.MustNew(t.TempDir())
			fixtureBase(t, s.Store)
			for digest, entry := range packages {
				switch mode {
				case "missing":
					delete(packages, digest)
					continue
				case "wrong-digest":
					entry.Digest = "sha256:" + strings.Repeat("0", 64)
				case "wrong-descriptor":
					entry.Metadata.Device.Name = "incompatible"
				}
				packages[digest] = entry
			}
			s.RestoreMachine = func(context.Context, string, string, string) error {
				t.Fatal("restore started before preflight")
				return nil
			}
			err := s.Restore(t.Context(), path)
			if err == nil {
				t.Fatal("accepted incompatible or missing package")
			}
			if mode == "missing" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("lost cause: %v", err)
			}
			devices, listErr := s.Store.ListDevices(t.Context())
			if listErr != nil {
				t.Fatal(listErr)
			}
			if len(devices) != 0 {
				t.Fatal("registered devices before preflight")
			}
			if _, err := s.Store.StackRegistration(t.Context(), "cluster"); err == nil {
				t.Fatal("registered stack before preflight")
			}
		})
	}
}

func TestDeviceRelayerPreservesReferencesOnly(t *testing.T) {
	s, path, _ := deviceCheckpointFixture(t)
	output := filepath.Join(t.TempDir(), "relayered")
	if err := s.Relayer(t.Context(), path, output); err != nil {
		t.Fatal(err)
	}
	assertDeviceStateOnly(t, output)
}

func TestDeviceProtectedSnapshotContainsStateOnly(t *testing.T) {
	s, path, _ := deviceCheckpointFixture(t)
	protected := filepath.Join(t.TempDir(), "protected")
	// Exercise fresh protected capture, which has its own streaming path.
	s.Runtime.(*deviceRuntime).frozen = 0
	if err := s.FreezeProtected(t.Context(), "cluster", protected, "test-password"); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "plain")
	if err := Unprotect(t.Context(), protected, plain, "test-password"); err != nil {
		t.Fatal(err)
	}
	assertDeviceStateOnly(t, plain)
	repacked := filepath.Join(t.TempDir(), "repacked")
	if err := Protect(t.Context(), path, repacked, "test-password"); err != nil {
		t.Fatal(err)
	}
	unpacked := filepath.Join(t.TempDir(), "unpacked")
	if err := Unprotect(t.Context(), repacked, unpacked, "test-password"); err != nil {
		t.Fatal(err)
	}
	assertDeviceStateOnly(t, unpacked)
}

func TestDeviceSnapshotRejectsEmbeddedCodeAndEscapedState(t *testing.T) {
	for _, mode := range []string{"legacy-library", "escaped-library", "escaped-directory", "host-path", "missing-digest"} {
		t.Run(mode, func(t *testing.T) {
			_, path, _ := deviceCheckpointFixture(t)
			b, err := Read(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			d := b.Devices["nic-one"]
			switch mode {
			case "legacy-library":
				b.Version = 3
				d.Files["library.so"] = File{}
			case "escaped-library":
				d.Files["files/../library.so"] = File{Path: "cluster/.devices/nic-one/library.so"}
			case "escaped-directory":
				d.Directories = []string{"files/../other"}
			case "host-path":
				d.Spec.Library = "/source/device.so"
			case "missing-digest":
				d.Spec.ImageDigest = ""
			}
			b.Devices["nic-one"] = d
			data, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			_, err = Read(t.Context(), path)
			if err == nil {
				t.Fatal("accepted invalid device snapshot")
			}
			if mode == "legacy-library" {
				want := "snapshot contains an embedded device library\n  device: cluster/nic-one\n  hint: capture a new snapshot that references the device package"
				if err.Error() != want {
					t.Fatalf("got %s; want %s", err, want)
				}
			}
		})
	}
}

func TestDevicePackageUnavailableDiagnostic(t *testing.T) {
	cause := errors.New("cache missing")
	s := Service{ResolveDevicePackage: func(context.Context, string) (deviceartifact.Entry, error) { return deviceartifact.Entry{}, cause }}
	digest := "sha256:" + strings.Repeat("a", 64)
	_, err := s.resolveDevicePackage(t.Context(), domain.VirtualDevice{Name: "lab/nic", Image: "registry.example/nic:latest", ImageDigest: digest})
	want := "checkpoint device package is unavailable\n  device: lab/nic\n  package digest: " + digest + "\n  package reference: registry.example/nic:latest\n  hint: pull or build the exact device package before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v; want %s", err, want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("lost cause")
	}
}

func TestDevicePackageValidationDiagnostics(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, mode := range []string{"unpinned", "unavailable-resolver", "digest", "library", "descriptor"} {
		t.Run(mode, func(t *testing.T) {
			d := domain.VirtualDevice{Name: "lab/nic", ImageDigest: digest}
			entry := deviceartifact.Entry{Digest: digest, LibraryPath: "/cache/device.so"}
			var want string
			switch mode {
			case "unpinned":
				d.ImageDigest = ""
				want = "checkpoint device has no pinned package\n  system error: device lab/nic"
			case "unavailable-resolver":
				want = "checkpoint device package resolution is unavailable"
			case "digest":
				entry.Digest = "different"
				want = "checkpoint device package digest does not match\n  device: lab/nic\n  expected digest: " + digest + "\n  actual digest: different"
			case "library":
				entry.LibraryPath = ""
				want = "checkpoint device package has no library path\n  system error: device lab/nic, package " + digest
			case "descriptor":
				entry.Metadata.Device.Name = "different"
				want = "checkpoint device descriptor does not match its package\n  device: lab/nic\n  package digest: " + digest
			}
			s := Service{ResolveDevicePackage: func(context.Context, string) (deviceartifact.Entry, error) { return entry, nil }}
			if mode == "unavailable-resolver" {
				s.ResolveDevicePackage = nil
			}
			_, err := s.resolveDevicePackage(t.Context(), d)
			if err == nil || err.Error() != want {
				t.Fatalf("got %v; want %s", err, want)
			}
		})
	}
}
