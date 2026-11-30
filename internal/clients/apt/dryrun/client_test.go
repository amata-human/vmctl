// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/apt"
)

func TestUnavailableReturnsUnsupportedOSSentinel(t *testing.T) {
	client := New()
	client.SetAvailable(false)

	available, err := client.Available()

	if available || err != apt.ErrOperationNotSupported {
		t.Fatalf("available = %v, error = %#v", available, err)
	}
}

func TestCanceledOperationsReturnTypedContextSentinel(t *testing.T) {
	operations := []struct {
		name      string
		operation apt.Operation
		run       func(*Client, context.Context) error
	}{
		{name: "update", operation: apt.OperationUpdate, run: func(client *Client, ctx context.Context) error { return client.Update(ctx) }},
		{name: "install", operation: apt.OperationInstall, run: func(client *Client, ctx context.Context) error { return client.Install(ctx, []string{"qemu-utils"}) }},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			client := New()

			err := operation.run(client, ctx)

			var typed *apt.Error
			if !errors.As(err, &typed) || typed.Operation != operation.operation || typed.Started || !errors.Is(err, apt.ErrContextCanceled) || !errors.Is(err, context.Canceled) || len(client.Actions()) != 0 {
				t.Fatalf("error = %v, typed = %#v, actions = %#v", err, typed, client.Actions())
			}
		})
	}
}

func TestInjectedFaultReturnsOnlySentinel(t *testing.T) {
	client := New()
	client.AddFault(Fault{Operation: apt.OperationUpdate, Err: &apt.Error{
		Operation: apt.OperationUpdate, Sentinel: apt.ErrNetworkUnavailable,
		Cause: errors.New("injected system cause"),
	}})

	err := client.Update(t.Context())

	if err != apt.ErrNetworkUnavailable {
		t.Fatalf("error = %#v, want ErrNetworkUnavailable sentinel", err)
	}
}

func TestInjectedUnknownFaultDefaultsToFailureSentinel(t *testing.T) {
	client := New()
	client.AddFault(Fault{Operation: apt.OperationInstall, Err: errors.New("arbitrary injected cause")})

	err := client.Install(t.Context(), []string{"qemu-utils"})

	if err != apt.ErrFailure {
		t.Fatalf("error = %#v, want ErrFailure sentinel", err)
	}
}
