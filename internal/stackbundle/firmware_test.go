// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

const restoreFirmwareReference = "registry.example/fw:mutable"

var restoreFirmwareDigest = "sha256:" + strings.Repeat("a", 64)

func firmwareRestoreFixture(t *testing.T) (Service, string) {
	t.Helper()
	s, path, _ := fixture(t)
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error {
		m.FirmwareImage = restoreFirmwareReference
		m.FirmwareDigest = restoreFirmwareDigest
		m.Firmware = "/captured-host/cache/firmware/firmware.fd"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	return s, path
}

func TestRestoreRelocatesPinnedFirmwareBeforeLoadingExecution(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/firmware:mutable", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	client := firmwareregistry.Client{}
	artifact, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(t.Context(), ref, []firmwareartifact.Bundle{artifact}, false); err != nil {
		t.Fatal(err)
	}
	s, path, _ := fixture(t)
	sourcePackages, err := firmwarepackage.New(s.Store)
	if err != nil {
		t.Fatal(err)
	}
	sourcePackages.Registry = client
	captured, err := sourcePackages.Prepare(t.Context(), ref.Name(), "", "x86_64", "q35")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error {
		m.FirmwareImage, m.FirmwareDigest, m.Firmware = ref.Name(), captured.Digest, captured.FirmwarePath
		m.MachineType = "q35"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	// A tag move must not select new firmware when restoring on another host.
	artifact.Metadata.Version = "2.0.0"
	if _, err := client.Push(t.Context(), ref, []firmwareartifact.Bundle{artifact}, true); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	destinationPackages, err := firmwarepackage.New(s.Store)
	if err != nil {
		t.Fatal(err)
	}
	destinationPackages.Registry = client
	s.ResolveFirmwarePackage = destinationPackages.Prepare
	loaded := false
	s.RestoreMachine = func(ctx context.Context, id, execution, accelerator string) error {
		if id != "one" {
			return nil
		}
		m, err := s.Store.Resolve(ctx, id)
		if err != nil {
			return err
		}
		// Exercise the same strict check that rejected the real Spark5 restore.
		if err := destinationPackages.CheckMachine(ctx, m); err != nil {
			return err
		}
		if m.Firmware == captured.FirmwarePath || !strings.HasPrefix(m.Firmware, s.Store.Dir()+string(os.PathSeparator)) || m.FirmwareDigest != captured.Digest || m.FirmwareImage != ref.Name() {
			return errors.New("execution restore received source-host firmware or changed its pin")
		}
		loaded = true
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if !loaded {
		t.Fatal("execution was not loaded")
	}
}

func TestRestoreFirmwareFailuresPrecedeRegistration(t *testing.T) {
	cause := errors.New("pinned firmware unavailable")
	for _, test := range []struct{ name, want string }{
		{"missing-pin", "captured firmware package digest"},
		{"missing-resolver", "firmware package restore is unavailable"},
		{"package-error", "restore firmware package cannot be resolved"},
		{"wrong-pin", "restored firmware package digest does not match its pin"},
		{"empty-path", "restored firmware package path is empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, path := firmwareRestoreFixture(t)
			if test.name == "missing-pin" {
				bundle, err := Read(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				one := bundle.Machines["one"]
				one.Spec.FirmwareDigest = ""
				bundle.Machines["one"] = one
				data, err := json.Marshal(bundle)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "bundle.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if test.name != "missing-resolver" {
				s.ResolveFirmwarePackage = func(context.Context, string, string, string, string) (firmwareartifact.Entry, error) {
					if test.name == "package-error" {
						return firmwareartifact.Entry{}, cause
					}
					if test.name == "wrong-pin" {
						return firmwareartifact.Entry{Digest: "sha256:" + strings.Repeat("b", 64), FirmwarePath: "/different/firmware.fd"}, nil
					}
					return firmwareartifact.Entry{Digest: restoreFirmwareDigest}, nil
				}
			}
			s.RestoreMachine = func(context.Context, string, string, string) error { return errors.New("unexpected execution load") }
			err := s.Restore(t.Context(), path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want %q", err, test.want)
			}
			if test.name == "package-error" && !errors.Is(err, cause) {
				t.Fatalf("lost resolver cause: %v", err)
			}
			machines, err := s.Store.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(machines) != 0 {
				t.Fatal("registered machines before firmware preflight completed")
			}
			if _, err := s.Store.StackRegistration(t.Context(), "cluster"); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("created stack before firmware preflight completed: %v", err)
			}
		})
	}
}
