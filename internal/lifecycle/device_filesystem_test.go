// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type filesystemBackend struct {
	backend.VM
	options backend.StartOptions
	stop    error
	called  bool
}

func (b *filesystemBackend) PrepareStart(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	b.called, b.options = true, options
	return nil, b.stop
}

func TestLaunchDerivesFilesystemGrantsFromCatalogIdentity(t *testing.T) {
	for _, operation := range []operation{operationStart, operationRestart} {
		t.Run(string(operation), func(t *testing.T) {
			root := t.TempDir()
			stop := errors.New("stop before runtime launch")
			b := &filesystemBackend{stop: stop}
			s := transitionService{Backend: b, StateDirectory: root}
			m := domain.Machine{ID: "machine", BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}, Devices: []domain.DeviceAttachment{
				{DeviceID: "shared", Descriptor: domain.DeviceDescriptor{Filesystem: true}},
				{DeviceID: "shared", Descriptor: domain.DeviceDescriptor{Filesystem: true}},
				{DeviceID: "stateless"},
			}}
			change := transitionChange{operation: operation, startOptions: backend.StartOptions{DeviceFilesystems: map[string]string{"shared": "/untrusted", "stateless": "/untrusted"}}}
			_, err := s.executeStart(t.Context(), change, m)
			if !errors.Is(err, stop) || !b.called {
				t.Fatalf("launch: %v", err)
			}
			if len(b.options.DeviceFilesystems) != 1 || b.options.DeviceFilesystems["shared"] != filepath.Join(root, "devices", "shared", "files") {
				t.Fatalf("grants=%v", b.options.DeviceFilesystems)
			}
			m.Devices[0].DeviceID = "../other"
			b.called = false
			if _, err := s.executeStart(t.Context(), change, m); !errors.Is(err, fs.ErrInvalid) || b.called {
				t.Fatalf("unsafe identity: %v", err)
			}
		})
	}
}

func TestLaunchDerivesDeviceStateDirectory(t *testing.T) {
	root := t.TempDir()
	stop := errors.New("stop before runtime launch")
	b := &filesystemBackend{stop: stop}
	s := transitionService{Backend: b, StateDirectory: root}
	m := domain.Machine{ID: "host", BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}}
	change := transitionChange{operation: operationStart, startOptions: backend.StartOptions{DeviceStateDirectory: "/untrusted"}}
	if _, err := s.executeStart(t.Context(), change, m); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if b.options.DeviceStateDirectory != root {
		t.Fatalf("scope=%v", b.options.DeviceStateDirectory)
	}
}
