// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/acl"
)

func TestGrantReadWriteClassifiesCanceledContextBeforeEffect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := New()

	err := client.GrantReadWrite(ctx, 1000, []string{"/dev/kvm"})

	var typed *acl.Error
	if !errors.As(err, &typed) || typed.Started || !errors.Is(err, acl.ErrContextCanceled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
	if len(client.Actions()) != 0 || len(client.Grants()) != 0 {
		t.Fatalf("actions = %#v, grants = %#v", client.Actions(), client.Grants())
	}
}

func TestInjectedFaultReturnsOnlySentinel(t *testing.T) {
	client := New()
	client.AddFault(Fault{Err: &acl.Error{
		Operation: acl.OperationGrantReadWrite, Sentinel: acl.ErrPermissionDenied,
		Cause: errors.New("injected system cause"),
	}})

	err := client.GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})

	if err != acl.ErrPermissionDenied {
		t.Fatalf("error = %#v, want ErrPermissionDenied sentinel", err)
	}
}

func TestInjectedUnknownFaultDefaultsToFailureSentinel(t *testing.T) {
	client := New()
	client.AddFault(Fault{Err: errors.New("arbitrary injected cause")})

	err := client.GrantReadWrite(t.Context(), 1000, []string{"/dev/kvm"})

	if err != acl.ErrFailure {
		t.Fatalf("error = %#v, want ErrFailure sentinel", err)
	}
}
