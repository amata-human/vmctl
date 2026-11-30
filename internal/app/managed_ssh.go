// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"maps"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/machinespec"
)

// ResolveManagedSSHPublicKey returns the public half of the state-owned SSH
// identity used by vm shell and image builds.
type ResolveManagedSSHPublicKey func(context.Context) (string, error)

func managedSSHPublicKey(ctx context.Context, resolve ResolveManagedSSHPublicKey) (string, bool, error) {
	if resolve == nil {
		return "", false, nil
	}
	key, err := resolve(ctx)
	if err != nil {
		return "", false, err
	}
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "ssh-ed25519 ") {
		return "", false, &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "managed SSH identity has an invalid public key",
			Fields: []diagnostic.Field{{Label: "expected format", Value: "an Ed25519 SSH public key"}},
			Hint:   "restore the managed identity or remove both identity files to generate a new key pair",
		}
	}
	return key, true, nil
}

func applyManagedSSHPublicKey(spec *machinespec.ResolvedMachineSpec, key string) error {
	environment := maps.Clone(spec.Environment)
	if environment == nil {
		environment = make(map[string]string)
	}
	environment[guestenv.SSHAuthorizedKeyEnvironment] = key
	resolved, err := machinespec.ResolveEnvironment(environment)
	if err != nil {
		return err
	}
	spec.Environment = resolved
	if spec.Provenance.Environment == nil {
		spec.Provenance.Environment = make(map[string]machinespec.Source)
	}
	spec.Provenance.Environment[guestenv.SSHAuthorizedKeyEnvironment] = machinespec.SourcePlatform
	return nil
}

// Keep the existing serialized environment when only the authorized-key comment
// changed. Different key material retains the desired value so normal stack
// drift validation rejects the update; malformed keys fail immediately.
func applyStackSSHPublicKey(spec *machinespec.ResolvedMachineSpec, key string, previous map[string]string) error {
	if saved := previous[guestenv.SSHAuthorizedKeyEnvironment]; saved != "" {
		equal, err := identity.PublicKeysEqual(saved, key)
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack SSH identity does not match the existing machine", Fields: []diagnostic.Field{{Label: "machine", Value: spec.Name}}, Cause: err}
		}
		if equal {
			key = saved
		}
	}
	return applyManagedSSHPublicKey(spec, key)
}
