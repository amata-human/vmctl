// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/apparmor"
)

func TestReloadClassifiesCanceledContextBeforeEffect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := New()

	err := client.Reload(ctx, "/profile")

	var typed *apparmor.Error
	if !errors.As(err, &typed) || typed.Started || !errors.Is(err, apparmor.ErrContextCanceled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, typed = %#v", err, typed)
	}
	if len(client.Actions()) != 0 || len(client.Loaded()) != 0 {
		t.Fatalf("actions = %#v, loaded = %#v", client.Actions(), client.Loaded())
	}
}

func TestInjectedFaultReturnsOnlySentinel(t *testing.T) {
	client := New()
	client.AddFault(Fault{Err: &apparmor.Error{
		Operation: apparmor.OperationReload, Sentinel: apparmor.ErrPermissionDenied,
		Cause: errors.New("injected system cause"),
	}})

	err := client.Reload(t.Context(), "/profile")

	if err != apparmor.ErrPermissionDenied {
		t.Fatalf("error = %#v, want ErrPermissionDenied sentinel", err)
	}
}

func TestInjectedUnknownFaultDefaultsToFailureSentinel(t *testing.T) {
	client := New()
	client.AddFault(Fault{Err: errors.New("arbitrary injected cause")})

	err := client.Reload(t.Context(), "/profile")

	if err != apparmor.ErrFailure {
		t.Fatalf("error = %#v, want ErrFailure sentinel", err)
	}
}

func TestUnavailableReturnsOnlyExecutableSentinel(t *testing.T) {
	client := New()
	client.SetAvailable(false)

	available, err := client.Available()

	if available || err != apparmor.ErrExecutableNotFound {
		t.Fatalf("available = %v, error = %#v", available, err)
	}
}
