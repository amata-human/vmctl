// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func TestResolveMachineDoesNotHydrateUnrelatedRows(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	healthy := domain.Machine{ID: "ab000000-0000-4000-8000-000000000000", Name: "target", Stack: "selected", State: domain.MachineStopped, CreatedAt: time.Now(), Env: map[string]string{"ROLE": "worker"}}
	healthy.Publications = []domain.PortPublication{{ListenAddress: "127.0.0.1", HostPort: 2222, GuestPort: 22, Protocol: "tcp"}}
	unrelated := domain.Machine{ID: "ab100000-0000-4000-8000-000000000000", Name: "unrelated", Stack: "other", State: domain.MachineStopped, CreatedAt: time.Now()}
	unrelated.Publications = []domain.PortPublication{
		{ListenAddress: "127.0.0.2", HostPort: 2222, GuestPort: 22, Protocol: "tcp"},
		{ListenAddress: "127.0.0.1", HostPort: 2222, GuestPort: 22, Protocol: "udp"},
	}
	for _, machine := range []domain.Machine{healthy, unrelated} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE machines SET created_at = ? WHERE id = ?", "invalid timestamp", unrelated.ID); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{healthy.Name, healthy.ID, healthy.ID[:12], strings.ToUpper(healthy.ID)} {
		got, err := store.Resolve(t.Context(), target)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", target, err)
		}
		if got.ID != healthy.ID || got.Env["ROLE"] != "worker" {
			t.Fatalf("Resolve(%q) = %+v", target, got)
		}
	}
	if _, err := store.Resolve(t.Context(), "missing"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("missing target: %v", err)
	}
	if _, err := store.Resolve(t.Context(), "ab"); !errors.Is(err, identifier.ErrAmbiguous) {
		t.Fatalf("ambiguous target: %v", err)
	}
	if _, err := store.Resolve(t.Context(), unrelated.Name); !errors.Is(err, errInvalidStateRow) {
		t.Fatalf("corrupt target: %v", err)
	}
	stackMachines, err := store.MachinesByStack(t.Context(), "selected")
	if err != nil || len(stackMachines) != 1 || stackMachines[0].ID != healthy.ID {
		t.Fatalf("stack selection = %+v, %v", stackMachines, err)
	}
	portMachines, err := store.MachinesByPublicationEndpoint(t.Context(), healthy.Publications[0].Endpoint())
	if err != nil || len(portMachines) != 1 || portMachines[0].ID != healthy.ID {
		t.Fatalf("port selection = %+v, %v", portMachines, err)
	}
}

func TestOwnedMediaLookupDoesNotReadUnrelatedVolumes(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	if err := store.AddVolume(t.Context(), domain.Volume{ID: "unrelated-volume", Name: "unrelated", Path: "/unused/disk.raw", SizeBytes: 1024, Phase: domain.VolumeReady, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE volumes SET created_at = ? WHERE id = ?", "invalid timestamp", "unrelated-volume"); err != nil {
		t.Fatal(err)
	}
	volumes, err := store.ListMediaVolumesOwnedByMachine(t.Context(), "target-machine")
	if err != nil || len(volumes) != 0 {
		t.Fatalf("owned media = %v, %v", volumes, err)
	}
}
