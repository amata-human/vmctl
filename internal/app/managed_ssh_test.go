// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestManagedSSHPublicKeyRejectsCorruptIdentity(t *testing.T) {
	_, _, err := managedSSHPublicKey(t.Context(), func(context.Context) (string, error) {
		return "not-an-ssh-key", nil
	})
	if err == nil || !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
		t.Fatalf("managedSSHPublicKey() error = %v", err)
	}
}

func TestStackSSHMigrationPreservesExistingEnvironment(t *testing.T) {
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	saved := strings.Replace(strings.TrimSpace(public), "vm-stack", "vm-managed", 1)
	env := map[string]string{guestenv.SSHAuthorizedKeyEnvironment: saved, "APP": "value"}
	spec := machinespec.ResolvedMachineSpec{Name: "existing", Environment: map[string]string{"APP": "value"}}
	if err := applyStackSSHPublicKey(&spec, strings.TrimSpace(public), env); err != nil {
		t.Fatal(err)
	}
	if spec.Environment[guestenv.SSHAuthorizedKeyEnvironment] != saved || spec.Environment["APP"] != "value" {
		t.Fatal("migration changed environment")
	}
	other, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPublic, err := other.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyStackSSHPublicKey(&spec, strings.TrimSpace(otherPublic), env); err != nil {
		t.Fatal(err)
	}
	if spec.Environment[guestenv.SSHAuthorizedKeyEnvironment] == saved {
		t.Fatal("concealed changed identity from drift validation")
	}
	env[guestenv.SSHAuthorizedKeyEnvironment] = "invalid"
	if err := applyStackSSHPublicKey(&spec, strings.TrimSpace(public), env); err == nil {
		t.Fatal("accepted malformed identity")
	}
}
