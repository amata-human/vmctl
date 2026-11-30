// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package identity

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
)

func TestEnsureConvergesWhenPrivateKeyPublicationAcknowledgementIsLost(t *testing.T) {
	directory := t.TempDir()
	controller := recoverymatrix.NewInjector(recoverymatrix.Injection{
		Occurrence: 2,
		Phase:      recoverymatrix.After,
	})
	created, err := Ensure(action.WithController(t.Context(), controller), directory)
	if err != nil {
		t.Fatalf("Ensure() error = %v; events = %#v", err, controller.Events())
	}
	if created.PrivateKeyPath == "" || created.PublicKey == "" {
		t.Fatalf("identity = %#v", created)
	}
	loaded, err := Ensure(t.Context(), directory)
	if err != nil || loaded != created {
		t.Fatalf("retry Ensure() = %#v, %v; want %#v", loaded, err, created)
	}
}
