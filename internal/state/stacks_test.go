// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func TestStackRegistrationLifecycle(t *testing.T) {
	store := MustNew(t.TempDir())
	created := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	registration := domain.StackRegistration{
		Name: "demo", Source: "/work/first.yaml", SourceDigest: "first-digest",
		MachineOrder: []string{"database", "api"}, CreatedAt: created, UpdatedAt: created,
	}
	if err := store.UpsertStackRegistration(t.Context(), registration); err != nil {
		t.Fatal(err)
	}

	updated := created.Add(time.Hour)
	registration.Source = "/work/moved.yaml"
	registration.SourceDigest = "second-digest"
	registration.MachineOrder = []string{"database", "worker", "api"}
	registration.CreatedAt = updated
	registration.UpdatedAt = updated
	if err := store.UpsertStackRegistration(t.Context(), registration); err != nil {
		t.Fatal(err)
	}

	got, err := store.StackRegistration(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != registration.Name || got.Source != registration.Source || got.SourceDigest != registration.SourceDigest ||
		!reflect.DeepEqual(got.MachineOrder, registration.MachineOrder) || !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updated) {
		t.Fatalf("stack registration = %#v", got)
	}
	listed, err := store.ListStackRegistrations(t.Context())
	if err != nil || len(listed) != 1 || listed[0].Name != "demo" {
		t.Fatalf("stack registrations = %#v, %v", listed, err)
	}

	if err := store.RemoveStackRegistration(t.Context(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.StackRegistration(t.Context(), "demo"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("removed stack registration error = %v", err)
	}
	if err := store.RemoveStackRegistration(t.Context(), "demo"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("repeated stack registration removal error = %v", err)
	}
}

func TestStackRegistrationRejectsCorruptMachineOrder(t *testing.T) {
	store := MustNew(t.TempDir())
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{
		Name: "demo", MachineOrder: []string{"node"}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE stack_registrations SET machine_order_json = '["node","node"]' WHERE name = 'demo'`); err != nil {
		t.Fatal(err)
	}
	_, err = store.ListStackRegistrations(t.Context())
	if err == nil || !strings.Contains(err.Error(), "saved state is invalid") {
		t.Fatalf("corrupt stack registration error = %v", err)
	}
}
